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
		return &pb.AccessTokenValidationResponse{ErrorMessage: msg}, nil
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
	if !s.namespaceLicensed(namespace) {
		return refused(unlicensedNamespaceMessage(namespace))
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
			SignIn:    signInBindingPB(token.SignInBinding),
		},
		App: s.convertAppToProto(&app),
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
// (contract R5); its user is the subject, not the App's owner. A token of
// a grant this hub does not know is refused.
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
	}
	return "the access token's grant is not supported", nil
}

// signInTokenApps loads, by id, the Apps of the sign-in tokens among
// tokens: what the snapshot checks them against (models.SignInAppRefusal).
// A failed lookup loads none, so the sign-in tokens are left out: the
// edge asks ValidateAccessToken for them.
func signInTokenApps(db *gorm.DB, tokens []models.AccessToken) map[uint]*models.App {
	var ids []uint
	for _, t := range tokens {
		if t.AgentType != "" && t.AppID != nil {
			ids = append(ids, *t.AppID)
		}
	}
	out := map[uint]*models.App{}
	if len(ids) == 0 {
		return out
	}
	var apps []models.App
	if err := db.Select("id", "user_id", "owner_type", "kind", "project_id", "managed_by_project").Where("id IN ?", ids).Find(&apps).Error; err != nil {
		logger.Log.Warn().Err(err).Msg("Loading the Apps of sign-in tokens for edge sync failed; the tokens are left out of the snapshot")
		return out
	}
	for i := range apps {
		out[apps[i].ID] = &apps[i]
	}
	return out
}

// signInBindingPB is a sign-in token's binding as sent to edges (TAS-84
// znqr.33, R13); nil for a token no sign-in client was issued, which edges
// then refuse on LLM routes.
func signInBindingPB(b models.SignInBinding) *pb.SignInBinding {
	if !b.IsSet() {
		return nil
	}
	out := &pb.SignInBinding{AgentType: b.AgentType, PolicyId: b.PolicyID, PolicyVersion: b.PolicyVersion}
	if b.ProjectID != nil {
		out.ProjectId = uint32(*b.ProjectID)
	}
	return out
}
