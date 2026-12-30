package grpc

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ValidateAccessToken looks up an MCP OAuth access token an edge does not
// hold (C-H1): one minted after the edge's last snapshot, which carries the
// tokens that existed then. The edge sends the token's SHA-256 only.
//
// A live token whose App the edge's namespace serves comes back with the
// App and the OAuth client, which the edge stores, so the request that
// presented the token is served. The same rule as the snapshot's applies:
// a token of an App outside the edge's namespace is not_found, as is an
// unknown, expired or revoked one, so the answer tells an edge nothing
// about other namespaces. The namespace is the edge credential's: a request
// naming another namespace, or an edge registered in another, is refused.
// A token whose user is disabled, or whose App is
// inactive or no longer the user's, is refused. Database faults are errors,
// never refusals: the edge then fails the request without caching.
func (s *ControlServer) ValidateAccessToken(ctx context.Context, req *pb.AccessTokenValidationRequest) (*pb.AccessTokenValidationResponse, error) {
	notFound := &pb.AccessTokenValidationResponse{NotFound: true, ErrorMessage: "invalid or expired access token"}
	refused := func(msg string) (*pb.AccessTokenValidationResponse, error) {
		return &pb.AccessTokenValidationResponse{ErrorMessage: msg, TokenRefused: true}, nil
	}
	log := logger.Log.With().Str("edge_id", req.EdgeId).Logger()

	if b, err := hex.DecodeString(req.TokenHash); err != nil || len(b) != 32 {
		return notFound, nil
	}

	// The namespace is the edge credential's, as for ValidateToken and the
	// edge's configuration; edges of an unlicensed namespace get nothing.
	namespace, err := s.callerNamespace(ctx, req.EdgeNamespace, req.EdgeId)
	if err != nil {
		return nil, err
	}
	// Not token_refused: that says nothing about the token, and also stands
	// for a license that could not be read.
	if !s.namespaceLicensed(namespace) {
		return &pb.AccessTokenValidationResponse{ErrorMessage: unlicensedNamespaceMessage(namespace)}, nil
	}

	var token models.AccessToken
	err = s.db.WithContext(ctx).Where("token = ?", models.OAuthSecretHashPrefix+req.TokenHash).First(&token).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return notFound, nil
	}
	if err != nil {
		log.Error().Err(err).Msg("Access token lookup failed")
		return nil, status.Error(codes.Internal, "access token validation failed")
	}
	if !time.Now().Before(token.ExpiresAt) {
		return notFound, nil
	}
	if token.AppID == nil {
		// Authorises nothing at the gateway; the edge would refuse it too.
		return refused("access token has no app binding")
	}

	var app models.App
	err = s.db.WithContext(ctx).Preload("LLMs").Preload("Tools").Preload("Datasources").
		Preload("ModelRouters").Preload("SemanticRouters").First(&app, *token.AppID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return refused("the access token's app no longer exists")
	}
	if err != nil {
		log.Error().Err(err).Uint("token_id", token.ID).Msg("App lookup for an access token failed")
		return nil, status.Error(codes.Internal, "access token validation failed")
	}
	if !s.shouldIncludeAppInResponse(app.Namespace, namespace) {
		return notFound, nil
	}
	if !app.IsActive {
		return refused(services.AppInactiveMessage)
	}
	if msg, err := accessTokenAppRefusal(s.db.WithContext(ctx), &token, &app); err != nil {
		log.Error().Err(err).Uint("token_id", token.ID).Msg("Agent binding lookup for an access token failed")
		return nil, status.Error(codes.Internal, "access token validation failed")
	} else if msg != "" {
		return refused(msg)
	}

	var user models.User
	err = s.db.WithContext(ctx).Select("id", "disabled").First(&user, token.UserID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && user.Disabled) {
		return refused("the access token's user is not active")
	}
	if err != nil {
		log.Error().Err(err).Uint("token_id", token.ID).Msg("User lookup for an access token failed")
		return nil, status.Error(codes.Internal, "access token validation failed")
	}

	var client models.OAuthClient
	err = s.db.WithContext(ctx).Where("client_id = ?", token.ClientID).First(&client).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return refused("the access token's client no longer exists")
	}
	if err != nil {
		log.Error().Err(err).Uint("token_id", token.ID).Msg("OAuth client lookup for an access token failed")
		return nil, status.Error(codes.Internal, "access token validation failed")
	}
	var clientUserID uint32
	if client.UserID != nil {
		clientUserID = uint32(*client.UserID)
	}

	if err := models.ReadAppBudgetModes(s.db.WithContext(ctx), &app); err != nil {
		log.Error().Err(err).Uint("token_id", token.ID).Msg("Reading the mode of the App's budget for an access token failed")
		return nil, status.Error(codes.Internal, "access token validation failed")
	}

	appConfig, err := s.convertAppToProto(&app)
	if err != nil {
		log.Error().Err(err).Uint("token_id", token.ID).Msg("Converting the App of an access token failed")
		return nil, status.Error(codes.Internal, "access token validation failed")
	}

	log.Debug().Uint("token_id", token.ID).Uint("app_id", app.ID).Msg("Access token validated for an edge")
	return &pb.AccessTokenValidationResponse{
		Valid: true,
		Token: &pb.AccessTokenConfig{
			Id:        uint32(token.ID),
			TokenHash: req.TokenHash,
			ClientId:  token.ClientID,
			UserId:    uint32(token.UserID),
			AppId:     uint32(app.ID),
			Scope:     token.Scope,
			ExpiresAt: timestamppb.New(token.ExpiresAt),
			CreatedAt: timestamppb.New(token.CreatedAt),
			UpdatedAt: timestamppb.New(token.UpdatedAt),
			Grant:     token.Grant,
			Identity:  token.Identity,
			SignIn:    signInBindingPB(token.SignInBinding, policyChecksums(s.db.WithContext(ctx), token.SignInBinding)),
		},
		App: appConfig,
		Client: &pb.OAuthClientConfig{
			Id:               uint32(client.ID),
			ClientId:         client.ClientID,
			ClientSecretHash: client.ClientSecret, // bcrypt hash, as in the snapshot
			ClientName:       client.ClientName,
			RedirectUris:     client.RedirectURIs,
			UserId:           clientUserID,
			Scope:            client.Scope,
			CreatedAt:        timestamppb.New(client.CreatedAt),
			UpdatedAt:        timestamppb.New(client.UpdatedAt),
		},
	}, nil
}

// accessTokenAppRefusal says why token may not be used as app, or "". A
// consented token (authorization code, refresh, device grant) is valid for
// an App its user owns. An ID-JAG token is valid for the Agent App its
// client is bound to, while the binding holds and the agent is active
// (contract R5); its user is the subject, not the App's owner. A WAG's
// token is valid for the Agent App the binding it was issued through leads
// to (wagTokenAppRefusal). A token of a grant this hub does not know is
// refused.
func accessTokenAppRefusal(db *gorm.DB, token *models.AccessToken, app *models.App) (string, error) {
	switch token.Grant {
	case "":
		if !app.OwnedBy(token.UserID) {
			return "the access token's app is not owned by its user", nil
		}
		// The edge's credential validator applies the same (znqr.171).
		return models.SignInAppRefusal(token, app), nil
	case models.AccessTokenGrantIDJAG:
		agent, err := models.OAuthClientAgentApp(db, token.ClientID)
		if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && agent.ID != app.ID) {
			return "the access token's client is no longer bound to its Agent", nil
		}
		if err != nil {
			return "", err
		}
		if !app.AgentUsable() {
			return "the access token's Agent is suspended or revoked", nil
		}
		return "", nil
	case models.AccessTokenGrantWAG:
		return wagTokenAppRefusal(db, token, app)
	}
	return "the access token's grant is not supported", nil
}

// wagTokenAppRefusal is accessTokenAppRefusal for a token issued for a
// Workload Authorization Grant (TAS-154): it is valid while its binding is
// approved and leads to app, a usable agent, and the binding's issuer is
// enabled and still accepts WAGs.
func wagTokenAppRefusal(db *gorm.DB, token *models.AccessToken, app *models.App) (string, error) {
	key, err := token.WAGBinding()
	if err != nil {
		return "the access token's identity is not valid", nil
	}
	binding, err := models.FindAppBinding(db, models.AppBindingTokenClient, key.IssuerID, key.TenantID, key.ClientID)
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && binding.AppID != app.ID) {
		return "the access token's client is no longer bound to its Agent", nil
	}
	if err != nil {
		return "", err
	}
	if binding.ApprovalStatus != models.TokenBindingApproved {
		return "the access token's client is not approved", nil
	}
	var issuer models.TokenIssuer
	err = db.Select("id", "enabled", "accept_wag").First(&issuer, key.IssuerID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && !(issuer.Enabled && issuer.AcceptWAG)) {
		return "the access token's issuer no longer accepts workload authorization grants", nil
	}
	if err != nil {
		return "", err
	}
	// AgentUsable is true for an App that is no agent.
	if !app.IsAgent() || !app.AgentUsable() {
		return "the access token's Agent is suspended or revoked", nil
	}
	return "", nil
}

// signInBindingPB is a sign-in token's binding as sent to edges (TAS-84
// znqr.33, R13); nil for a token no sign-in client was issued, which edges
// then refuse on LLM routes. checksums are policyChecksums of it.
func signInBindingPB(b models.SignInBinding, checksums map[[2]string]string) *pb.SignInBinding {
	if !b.IsSet() {
		return nil
	}
	out := &pb.SignInBinding{AgentType: b.AgentType, PolicyId: b.PolicyID, PolicyVersion: b.PolicyVersion,
		PolicyChecksum: checksums[[2]string{b.PolicyID, b.PolicyVersion}]}
	if b.ProjectID != nil {
		out.ProjectId = uint32(*b.ProjectID)
	}
	return out
}

// policyChecksums is models.PolicyChecksums for edges. The checksum is
// information only, so tokens go out without one when it cannot be read.
func policyChecksums(db *gorm.DB, bindings ...models.SignInBinding) map[[2]string]string {
	out, err := models.PolicyChecksums(db, bindings...)
	if err != nil {
		logger.Log.Warn().Err(err).Msg("The checksums of sign-in tokens' policies could not be read; edges record the policies without them")
	}
	return out
}
