package grpc

import (
	"context"
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	svctokenauth "github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// tokenUserSyncsMax bounds the SyncTokenUser requests handled at once on
// this replica; more wait for as long as their edge does.
const tokenUserSyncsMax = 32

// tokenUserSyncTimeout bounds one request, whatever deadline the edge set.
const tokenUserSyncTimeout = 10 * time.Second

// headlessTokenUsersMessage is what an edge logs when a headless control
// plane holds its connection.
const headlessTokenUsersMessage = "this is a headless control plane, which does not update users' groups from tokens: a full Studio has to apply the change"

// SyncTokenUser gives the user of a token the groups its groups claim maps
// to, and answers with the user's links as they are then (TAS-84 znqr.312).
// The hub validates the token itself, against its own configuration of the
// issuer, and reads the subject and the groups from it. It never creates or
// links a user: a subject with no link is refused.
//
// Only a verdict on the token or its user is an answer. A fault of the hub
// (the database cannot be read, the issuer's keys cannot be fetched, the
// namespace is not licensed or its license could not be checked) is an
// error, so the edge has the client retry instead of refusing its token.
func (s *ControlServer) SyncTokenUser(ctx context.Context, req *pb.SyncTokenUserRequest) (*pb.SyncTokenUserResponse, error) {
	namespace, err := s.callerNamespace(ctx, req.EdgeNamespace, req.EdgeId)
	if err != nil {
		return nil, err
	}
	p := s.tokenUserProvision.Load()
	if p == nil && s.config.Headless {
		// Not Unimplemented, which an edge takes for an older control plane
		// and serves the token with the groups it holds (znqr.367).
		return nil, status.Error(codes.FailedPrecondition, headlessTokenUsersMessage)
	}
	if p == nil {
		return nil, status.Error(codes.Unimplemented, "this control plane does not resolve token users")
	}
	tokens, ok := p.tokens.(svctokenauth.GroupsTokenValidator)
	if !ok {
		return nil, status.Error(codes.Unimplemented, "this control plane does not update groups from tokens")
	}
	token := tokenauth.BearerToken(req.Token)
	if req.IssuerId == 0 || token == "" {
		return nil, status.Error(codes.InvalidArgument, "the request names no issuer or token")
	}
	// Edges of an unlicensed namespace hold no links, so they do not ask;
	// IsNamespaceLicensed also says so when it cannot read the database.
	if !s.namespaceLicensed(namespace) {
		return nil, status.Error(codes.FailedPrecondition, unlicensedNamespaceMessage(namespace))
	}
	log := logger.Log.With().Str("edge_id", req.EdgeId).Uint32("issuer_id", req.IssuerId).Logger()
	unavailable := func(err error, what string) (*pb.SyncTokenUserResponse, error) {
		log.Error().Err(err).Msg("Token user groups: " + what)
		return nil, status.Error(codes.Unavailable, what)
	}
	answer := func(st pb.SyncTokenUserResponse_Status, reason string) (*pb.SyncTokenUserResponse, error) {
		log.Info().Str("reason", reason).Msg("Token user groups: refused the token an edge sent")
		return &pb.SyncTokenUserResponse{Status: st, Reason: reason}, nil
	}

	ctx, cancel := context.WithTimeout(ctx, tokenUserSyncTimeout)
	defer cancel()
	select {
	case p.syncs <- struct{}{}:
		defer func() { <-p.syncs }()
	case <-ctx.Done():
		return nil, status.Error(codes.Unavailable, "too many requests")
	}

	var issuer models.TokenIssuer
	if err := s.db.First(&issuer, req.IssuerId).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return answer(pb.SyncTokenUserResponse_INVALID_TOKEN, "the issuer does not exist")
	} else if err != nil {
		return unavailable(err, "the issuer could not be read")
	}
	if !issuer.Enabled {
		return answer(pb.SyncTokenUserResponse_INVALID_TOKEN, "the issuer is disabled")
	}
	issuer.ApplyDefaults()
	if !issuer.ManagesGroups() {
		return &pb.SyncTokenUserResponse{Status: pb.SyncTokenUserResponse_SYNCED}, nil
	}

	res, err := tokens.ValidateGroupsToken(ctx, token, issuer.ID)
	switch reason := tokenauth.ReasonOf(err); {
	case err == nil:
	case reason == "", reason == tokenauth.ReasonJWKSUnavailable, reason == tokenauth.ReasonIssuerUnusable:
		return unavailable(err, "the token could not be checked")
	default:
		return answer(pb.SyncTokenUserResponse_INVALID_TOKEN, string(reason))
	}
	if res == nil || res.IssuerID != issuer.ID {
		return answer(pb.SyncTokenUserResponse_INVALID_TOKEN, "the token is not the issuer's")
	}
	subject, ok := tokenauth.UserSubject(res.Identity, res.ClientID)
	if !ok {
		return answer(pb.SyncTokenUserResponse_REFUSED, "the token has no verified user subject")
	}
	// ResolveTokenUser would create the user of an unlinked subject.
	if _, err := models.FindExternalIdentity(s.db, issuer.ID, subject); errors.Is(err, gorm.ErrRecordNotFound) {
		return answer(pb.SyncTokenUserResponse_REFUSED, "no user is linked to the subject")
	} else if err != nil {
		return unavailable(err, "the subject's link could not be read")
	}
	r, err := p.users.ResolveTokenUser(ctx, tokenUserRequest(&issuer, subject, res))
	if err != nil {
		return unavailable(err, "the user's groups could not be updated")
	}
	switch r.Status {
	case services.TokenUserResolved:
	case services.TokenUserTokenRefused:
		return answer(pb.SyncTokenUserResponse_INVALID_TOKEN, r.Reason)
	default:
		return answer(pb.SyncTokenUserResponse_REFUSED, r.Reason)
	}

	// Read afresh: the cached links are of before the change.
	sources, err := readUserLinkSources(s.db, r.User.ID)
	if err != nil {
		return unavailable(err, "the user's links could not be read")
	}
	links, err := namespaceUserLinks(s.db, models.CanonicalNamespace(namespace), sources)
	if err != nil {
		return unavailable(err, "the user's links could not be read")
	}
	if len(links) == 0 {
		return answer(pb.SyncTokenUserResponse_REFUSED, "the user has no link that an edge may resolve")
	}
	return &pb.SyncTokenUserResponse{Status: pb.SyncTokenUserResponse_SYNCED, UserLinks: links}, nil
}
