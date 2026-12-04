package grpc

import (
	"context"
	"errors"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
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
// approval is PENDING. Anything else is REFUSED.
func (s *ControlServer) ProvisionTokenClient(ctx context.Context, req *pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
	refused := func(reason string) (*pb.ProvisionTokenClientResponse, error) {
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_REFUSED, Reason: reason}, nil
	}
	if req.IssuerId == 0 || req.ClientId == "" {
		return refused("the request names no issuer or client")
	}
	namespace := s.edgeManagementService.GetNamespaceForEdge(req.EdgeNamespace)
	if req.EdgeId != "" {
		var edge models.EdgeInstance
		if err := edge.GetByEdgeID(s.db, req.EdgeId); err == nil {
			namespace = edge.Namespace
		}
	}
	if !s.namespaceLicensed(namespace) {
		return refused(unlicensedNamespaceMessage(namespace))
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
	}

	switch res.Status {
	case tokenauth.ProvisionPending:
		log.Info().Uint("app_id", res.AppID).Msg("Token client's App awaits approval")
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_PENDING, AppId: uint32(res.AppID)}, nil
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

// readyTokenClient answers READY, with the App, when the client's binding
// is live for namespace; nil when it is not.
func (s *ControlServer) readyTokenClient(namespace string, key tokenbinding.Key) (*pb.ProvisionTokenClientResponse, error) {
	table, err := liveTokenBindings(s.db, models.CanonicalNamespace(namespace), key)
	if err != nil {
		logger.Log.Error().Err(err).Msg("Reading a token client's live binding failed")
		return nil, status.Error(codes.Internal, "reading the client's binding failed")
	}
	appID, ok := table[key]
	if !ok {
		return nil, nil
	}
	var app models.App
	if err := s.db.Preload("LLMs").Preload("Tools").Preload("Datasources").Preload("ModelRouters").Preload("SemanticRouters").
		First(&app, appID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		logger.Log.Error().Err(err).Uint32("app_id", appID).Msg("Reading a token client's App failed")
		return nil, status.Error(codes.Internal, "reading the client's App failed")
	}
	return &pb.ProvisionTokenClientResponse{
		Status: pb.ProvisionTokenClientResponse_READY, AppId: appID, App: s.convertAppToProto(&app),
	}, nil
}

// boundTokenClient is ProvisionClient without auto-provisioning: what the
// client's binding says, if it has one.
func boundTokenClient(db *gorm.DB, key tokenbinding.Key) (*tokenauth.ProvisionResult, error) {
	var b models.AppTokenBinding
	err := db.Where("issuer_id = ? AND tenant_id = ? AND client_id = ?", key.IssuerID, key.TenantID, key.ClientID).First(&b).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionRefused, Reason: "the client is not bound, and auto-provisioning does not run here"}, nil
	case err != nil:
		return nil, err
	case b.ApprovalStatus == models.TokenBindingPending:
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionPending, AppID: b.AppID}, nil
	default:
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionReady, AppID: b.AppID}, nil
	}
}
