package grpc

import (
	"context"
	"errors"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TokenClientProvisioner provisions Apps for token clients
// (tokenauth.Service, Enterprise).
type TokenClientProvisioner interface {
	ProvisionClient(ctx context.Context, req tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error)
}

// SetTokenClientProvisioner has ProvisionTokenClient auto-provision Apps
// for unbound clients. Without one (a Community Edition hub, a headless
// control plane) it answers for bound clients only.
func (s *ControlServer) SetTokenClientProvisioner(p TokenClientProvisioner) {
	s.tokenClientProvisioner = p
}

// ProvisionTokenClient resolves a token client an edge cannot serve from
// its binding table and database (TAS-51): a client whose binding is live
// for the edge's namespace is READY, with its App, so an edge that does not
// hold the App yet stores it and serves the request; an unbound client is
// auto-provisioned an App when the token's permissions match template
// mappings (the provisioner matches them itself); a client whose App awaits
// approval is PENDING. Anything else is REFUSED. A request with an
// agent_app_id is for that agent App (readyAgentApp) and one with an app_id for
// that App as it is now; neither provisions anything.
func (s *ControlServer) ProvisionTokenClient(ctx context.Context, req *pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
	refused := func(reason string) (*pb.ProvisionTokenClientResponse, error) {
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_REFUSED, Reason: reason}, nil
	}
	if req.AgentAppId == 0 && req.AppId == 0 && (req.IssuerId == 0 || req.ClientId == "") {
		return refused("the request names no issuer or client")
	}
	namespace, err := s.callerNamespace(ctx, req.EdgeNamespace, req.EdgeId)
	if err != nil {
		return nil, err
	}
	if !s.namespaceLicensed(namespace) {
		return refused(unlicensedNamespaceMessage(namespace))
	}
	if req.AgentAppId != 0 {
		resp, err := s.readyAgentApp(namespace, req.AgentAppId)
		if resp == nil && err == nil {
			return refused("the agent App is not live for this edge's namespace")
		}
		return resp, err
	}
	if req.AppId != 0 {
		// Whatever its state: an edge that holds the App must learn that it
		// was switched off, or is gone. The refusal names the App, which an
		// older control plane's does not, and is the same for a deleted App,
		// another namespace's and one that never was.
		gone := &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_REFUSED, AppId: req.AppId,
			Reason: "this edge's namespace has no such App"}
		if ok, err := s.tokenClientAppInNamespace(uint(req.AppId), namespace); err != nil {
			return nil, err
		} else if !ok {
			return gone, nil
		}
		resp, err := s.readyApp(req.AppId)
		if resp == nil && err == nil {
			return gone, nil
		}
		return resp, err
	}
	key := tokenbinding.Key{IssuerID: req.IssuerId, TenantID: req.TenantId, ClientID: req.ClientId}
	log := logger.Log.With().Str("edge_id", req.EdgeId).Uint32("issuer_id", req.IssuerId).Str("client_id", req.ClientId).Logger()

	if resp, err := s.readyTokenClient(namespace, key); resp != nil || err != nil {
		return resp, err
	}

	var res *tokenauth.ProvisionResult
	if s.tokenClientProvisioner != nil {
		var err error
		res, err = s.tokenClientProvisioner.ProvisionClient(ctx, tokenauth.ProvisionRequest{
			IssuerID: uint(req.IssuerId), TenantID: req.TenantId, ClientID: req.ClientId, Permissions: req.Permissions,
		})
		if err != nil {
			log.Error().Err(err).Msg("Provisioning an App for a token client failed")
			return nil, status.Error(codes.Internal, "provisioning the client failed")
		}
	} else {
		var err error
		if res, err = boundTokenClient(s.db, key); err != nil {
			log.Error().Err(err).Msg("Reading a token client's binding failed")
			return nil, status.Error(codes.Internal, "reading the client's binding failed")
		}
		if res.Status == tokenauth.ProvisionReady {
			// Approved but, as read above, not live here: nothing has
			// changed it since, unlike after a provisioner.
			return refused("the client's App is not live for this edge's namespace")
		}
	}

	switch res.Status {
	case tokenauth.ProvisionPending:
		// Only for an App this edge would serve: another namespace's
		// client is refused as one not live here. The App's ID stays on
		// the hub (the edge needs it only with READY).
		if ok, err := s.tokenClientAppInNamespace(res.AppID, namespace); err != nil {
			return nil, err
		} else if !ok {
			return refused("the client's App is not live for this edge's namespace")
		}
		log.Info().Uint("app_id", res.AppID).Msg("Token client's App awaits approval")
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_PENDING}, nil
	case tokenauth.ProvisionReady:
		resp, err := s.readyTokenClient(namespace, key)
		if resp != nil || err != nil {
			log.Info().Uint("app_id", res.AppID).Msg("Token client resolved")
			return resp, err
		}
		// Bound and approved, but not live here: the App, its key, its
		// owner or the issuer is off, or the App is another namespace's.
		return refused("the client's App is not live for this edge's namespace")
	default:
		log.Debug().Str("reason", res.Reason).Msg("Token client refused")
		return refused(res.Reason)
	}
}

// tokenClientAppInNamespace reports whether the App is one an edge in
// namespace serves: global, or in that namespace (as liveTokenBindings).
func (s *ControlServer) tokenClientAppInNamespace(appID uint, namespace string) (bool, error) {
	var app models.App
	err := s.db.Select("id", "namespace").First(&app, appID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		logger.Log.Error().Err(err).Uint("app_id", appID).Msg("Reading a token client's App failed")
		return false, status.Error(codes.Internal, "reading the client's App failed")
	}
	return app.Namespace == "" || models.CanonicalNamespace(app.Namespace) == models.CanonicalNamespace(namespace), nil
}

// readyTokenClient answers READY, with the App, when the client's binding
// is live for namespace; nil when it is not.
func (s *ControlServer) readyTokenClient(namespace string, key tokenbinding.Key) (*pb.ProvisionTokenClientResponse, error) {
	table, err := liveTokenBindings(s.db, models.CanonicalNamespace(namespace), key)
	if err != nil {
		logger.Log.Error().Err(err).Msg("Reading a token client's live binding failed")
		return nil, status.Error(codes.Internal, "reading the client's binding failed")
	}
	binding, ok := table[key]
	appID := binding.AppID
	if !ok || binding.Off {
		return nil, nil
	}
	return s.readyApp(appID)
}

// readyAgentApp answers READY, with the App, when appID is an agent App that
// the edges of namespace serve; nil when it is not. How the agent signs in is
// not looked at: the edge asks for one whose binding it was sent as live, and
// gets every App of its namespace with the configuration anyway.
func (s *ControlServer) readyAgentApp(namespace string, appID uint32) (*pb.ProvisionTokenClientResponse, error) {
	failed := func(err error) error {
		logger.Log.Error().Err(err).Uint32("app_id", appID).Msg("Reading an agent App's state failed")
		return status.Error(codes.Internal, "reading the agent App failed")
	}
	var states []services.AppState
	if err := services.JoinAppOwner(s.db.Model(&models.App{})).Select(services.AppStateColumns).
		Where("apps.id = ? AND apps.kind = ? AND (apps.namespace = '' OR apps.namespace = ?)", appID, models.AppKindAgent, models.CanonicalNamespace(namespace)).
		Scan(&states).Error; err != nil {
		return nil, failed(err)
	}
	if len(states) == 0 {
		return nil, nil
	}
	notServed, err := services.AppsNotServed(s.db, states)
	if err != nil {
		return nil, failed(err)
	}
	if notServed(states[0]) != "" {
		return nil, nil
	}
	return s.readyApp(appID)
}

// readyApp is the READY answer with the App; nil when there is none.
func (s *ControlServer) readyApp(appID uint32) (*pb.ProvisionTokenClientResponse, error) {
	var app models.App
	if err := s.db.Preload("LLMs").Preload("Tools").Preload("Datasources").Preload("ModelRouters").Preload("SemanticRouters").
		First(&app, appID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		logger.Log.Error().Err(err).Uint32("app_id", appID).Msg("Reading a token client's App failed")
		return nil, status.Error(codes.Internal, "reading the client's App failed")
	}
	if err := models.ReadAppBudgetModes(s.db, &app); err != nil {
		logger.Log.Error().Err(err).Uint32("app_id", appID).Msg("Reading the mode of the budget of a token client's App failed")
		return nil, status.Error(codes.Internal, "reading the client's App failed")
	}
	appConfig, err := s.convertAppToProto(&app)
	if err != nil {
		logger.Log.Error().Err(err).Uint32("app_id", appID).Msg("Converting a token client's App failed")
		return nil, status.Error(codes.Internal, "reading the client's App failed")
	}
	return &pb.ProvisionTokenClientResponse{
		Status: pb.ProvisionTokenClientResponse_READY, AppId: appID, App: appConfig,
		Agent: app.IsAgent(),
	}, nil
}

// boundTokenClient is ProvisionClient without auto-provisioning: what the
// client's binding says, if it has one.
func boundTokenClient(db *gorm.DB, key tokenbinding.Key) (*tokenauth.ProvisionResult, error) {
	var b models.AppTokenBinding
	err := db.Where("kind = ? AND issuer_id = ? AND tenant_id = ? AND client_id = ?", models.AppBindingTokenClient, key.IssuerID, key.TenantID, key.ClientID).First(&b).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionRefused, Reason: "the client is not bound, and auto-provisioning does not run here"}, nil
	case err != nil:
		return nil, err
	case b.ApprovalStatus == models.TokenBindingPending:
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionPending, AppID: b.AppID}, nil
	case b.ApprovalStatus == models.TokenBindingApproved:
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionReady, AppID: b.AppID}, nil
	default:
		// Rejected (an agent member an approver refused), or a status this
		// build does not know: refused, never taken for approved.
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionRefused, AppID: b.AppID, Reason: "the client's binding is " + b.ApprovalStatus}, nil
	}
}
