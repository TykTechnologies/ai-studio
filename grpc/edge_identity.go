package grpc

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// edgeIdentity is what an edge authenticated as (E-H4,
// midsommar-clean-vhgj.10). The namespace comes from the credential, never
// from the request: an edge token is bound to one namespace, and the legacy
// shared GRPC_AUTH_TOKEN (or _NEXT) authenticates the default namespace
// only.
type edgeIdentity struct {
	// tokenID is the edge token's ID; empty for the legacy shared token.
	tokenID string
	// namespace is canonical (models.CanonicalNamespace).
	namespace string
}

type edgeIdentityKey struct{}

func withEdgeIdentity(ctx context.Context, id edgeIdentity) context.Context {
	return context.WithValue(ctx, edgeIdentityKey{}, id)
}

// EdgeContext returns ctx as the handlers see a call from an edge that
// authenticated with the shared token for namespace. Only for in-process
// callers that call the handlers directly instead of over gRPC (tests in
// other modules); a gRPC call always goes through authenticate.
func EdgeContext(ctx context.Context, namespace string) context.Context {
	return withEdgeIdentity(ctx, edgeIdentity{namespace: models.CanonicalNamespace(namespace)})
}

// edgeIdentityFrom returns the identity authenticate put in ctx.
func edgeIdentityFrom(ctx context.Context) (edgeIdentity, bool) {
	id, ok := ctx.Value(edgeIdentityKey{}).(edgeIdentity)
	return id, ok
}

// edgeNamespace is the namespace the calling edge's credential is for. It
// replaces every read of a request's EdgeNamespace. A context without an
// identity (the interceptors always set one) gets no namespace, so every
// check against it fails closed.
func edgeNamespace(ctx context.Context) string {
	id, _ := edgeIdentityFrom(ctx)
	return id.namespace
}

// errNoAuthTokens: neither an edge token nor the legacy token can match.
var errNoAuthTokens = status.Error(codes.Unauthenticated, "authentication required but no tokens configured")

// authenticate checks the edge's credential and returns ctx carrying the
// identity it authenticated as. An edg_ token is looked up by its hash and
// must not be revoked; any other value is compared with the legacy shared
// token and its rotation successor (default namespace only).
func (s *ControlServer) authenticate(ctx context.Context) (context.Context, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "missing metadata")
	}
	tokens := md.Get("authorization")
	if len(tokens) == 0 {
		return nil, status.Error(codes.Unauthenticated, "missing authorization token")
	}
	header := tokens[0]

	if raw, ok := strings.CutPrefix(header, "Bearer "); ok && strings.HasPrefix(raw, models.EdgeTokenPrefix) {
		row, err := models.LookupEdgeToken(s.db.WithContext(ctx), raw)
		if err != nil {
			if errors.Is(err, models.ErrEdgeTokenInvalid) {
				logger.Log.Warn().Msg("Authentication failed: unknown or revoked edge token")
				return nil, status.Error(codes.Unauthenticated, "invalid or revoked edge token")
			}
			logger.Log.Error().Err(err).Msg("Edge token lookup failed")
			return nil, status.Error(codes.Unavailable, "edge token lookup failed")
		}
		if err := models.TouchEdgeToken(s.db.WithContext(ctx), row.ID); err != nil {
			logger.Log.Debug().Err(err).Str("token_id", row.ID).Msg("Failed to record edge token use")
		}
		return withEdgeIdentity(ctx, edgeIdentity{
			tokenID:   row.ID,
			namespace: models.CanonicalNamespace(s.edgeManagementService.GetNamespaceForEdge(row.Namespace)),
		}), nil
	}

	// SECURITY: fail closed when no shared token is configured.
	if s.config.AuthToken == "" && s.config.NextAuthToken == "" {
		logger.Log.Error().Msg("🔒 SECURITY: No shared authentication token configured and no edge token presented - rejecting connection")
		return nil, errNoAuthTokens
	}
	legacy := edgeIdentity{namespace: models.DefaultNamespace}
	// Constant-time: the shared token is a hub-wide credential (jyx.67).
	if s.config.AuthToken != "" && bearerMatches(header, s.config.AuthToken) {
		return withEdgeIdentity(ctx, legacy), nil
	}
	if s.config.NextAuthToken != "" && bearerMatches(header, s.config.NextAuthToken) {
		logger.Log.Debug().Msg("Edge authenticated with next token (rotation in progress)")
		return withEdgeIdentity(ctx, legacy), nil
	}

	logger.Log.Warn().Msg("Authentication failed: invalid authorization token")
	return nil, status.Error(codes.Unauthenticated, "invalid authorization token")
}

// identityStream gives a stream handler the authenticated context.
type identityStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *identityStream) Context() context.Context { return s.ctx }

// requestNamespace checks the namespace a request names against the
// credential's and returns the credential's. An empty request namespace is
// the edge leaving it to the hub. A request naming another namespace is
// refused rather than silently answered for the credential's: the edge is
// misconfigured, and saying so is clearer than serving it another tenant's
// view of its own name.
func (s *ControlServer) requestNamespace(ctx context.Context, requested string) (string, error) {
	ns := edgeNamespace(ctx)
	if ns == "" {
		return "", status.Error(codes.Unauthenticated, "no authenticated edge identity")
	}
	if requested != "" && models.CanonicalNamespace(s.edgeManagementService.GetNamespaceForEdge(requested)) != ns {
		return "", status.Errorf(codes.PermissionDenied, "token is for namespace %q, not %q", ns, requested)
	}
	return ns, nil
}

// edgeInNamespace checks that edgeID, when registered, is registered in the
// credential's namespace: a token of one namespace cannot act for another
// namespace's edge. registered is false for an edge ID with no
// registration (and for an empty one).
func (s *ControlServer) edgeInNamespace(ctx context.Context, ns, edgeID string) (registered bool, err error) {
	if edgeID == "" {
		return false, nil
	}
	var edge models.EdgeInstance
	switch err := edge.GetByEdgeID(s.db.WithContext(ctx), edgeID); {
	case errors.Is(err, gorm.ErrRecordNotFound):
		return false, nil
	case err != nil:
		return false, status.Error(codes.Unavailable, "failed to look up edge instance")
	}
	if models.CanonicalNamespace(edge.Namespace) != ns {
		return true, status.Error(codes.PermissionDenied, edgeElsewhereMessage(edgeID, edge.Namespace, ns))
	}
	return true, nil
}

// edgeElsewhereMessage tells an edge its ID belongs to another namespace.
func edgeElsewhereMessage(edgeID, registeredNS, tokenNS string) string {
	return fmt.Sprintf("edge %q is registered in namespace %q; this token is for namespace %q",
		edgeID, models.CanonicalNamespace(registeredNS), tokenNS)
}

// callerNamespace is requestNamespace and edgeInNamespace together: the
// namespace a call from edgeID naming requested is answered for.
func (s *ControlServer) callerNamespace(ctx context.Context, requested, edgeID string) (string, error) {
	ns, err := s.requestNamespace(ctx, requested)
	if err != nil {
		return "", err
	}
	if _, err := s.edgeInNamespace(ctx, ns, edgeID); err != nil {
		return "", err
	}
	return ns, nil
}

// edgeTokenRevoked reports whether ctx's edge token has been revoked since
// it authenticated (always false for the legacy token). A failed lookup is
// not a revocation: the next heartbeat checks again.
func (s *ControlServer) edgeTokenRevoked(ctx context.Context) bool {
	id, _ := edgeIdentityFrom(ctx)
	if id.tokenID == "" {
		return false
	}
	live, err := models.EdgeTokenLive(s.db, id.tokenID)
	if err != nil {
		logger.Log.Warn().Err(err).Str("token_id", id.tokenID).Msg("Failed to check the edge token; checking again at the next heartbeat")
		return false
	}
	return !live
}

// pluginsOutside returns the payloads' plugin IDs that do not run in
// namespace: neither global (no namespace) nor the namespace's. An edge
// cannot feed another namespace's plugin. Unknown plugin IDs are not
// listed: delivery refuses them as before.
func (s *ControlServer) pluginsOutside(ctx context.Context, namespace string, payloads []*pb.PluginControlPayload) (map[uint32]bool, error) {
	ids := make([]uint32, 0, len(payloads))
	seen := make(map[uint32]bool, len(payloads))
	for _, p := range payloads {
		if !seen[p.PluginId] {
			seen[p.PluginId] = true
			ids = append(ids, p.PluginId)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []models.Plugin
	if err := s.db.WithContext(ctx).Unscoped().Select("id", "namespace").Where("id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, status.Error(codes.Unavailable, "failed to look up the payloads' plugins")
	}
	outside := map[uint32]bool{}
	for _, r := range rows {
		if r.Namespace != "" && models.CanonicalNamespace(r.Namespace) != namespace {
			outside[uint32(r.ID)] = true
		}
	}
	return outside, nil
}
