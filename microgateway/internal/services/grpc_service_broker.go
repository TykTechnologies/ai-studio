package services

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto/microgateway_management"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ControlPayloadQueueInterface defines the interface for queuing control payloads
type ControlPayloadQueueInterface interface {
	QueuePayload(pluginID uint, payload []byte, correlationID string, metadata map[string]string) error
	GetPendingCount() int64
}

// LicensingServiceInterface defines the interface for license checking
// This is a minimal interface to avoid circular imports with the licensing package
type LicensingServiceInterface interface {
	IsValid() bool
	DaysLeft() int
}

// MicrogatewayManagementServer implements the gRPC service for plugin-to-host communication
type MicrogatewayManagementServer struct {
	pb.UnimplementedMicrogatewayManagementServiceServer
	db                    *gorm.DB
	gatewayService        GatewayServiceInterface
	budgetService         BudgetServiceInterface
	managementService     ManagementServiceInterface
	cryptoService         CryptoServiceInterface
	controlPayloadQueue   ControlPayloadQueueInterface
	licensingMu           sync.RWMutex
	licensingService      LicensingServiceInterface
	// storeRequestBodies is ANALYTICS_STORE_REQUESTS: whether this gateway
	// keeps request bodies at all (LLMInfo.stores_request_bodies).
	storeRequestBodies bool
}

// NewMicrogatewayManagementServer creates a new service broker server
func NewMicrogatewayManagementServer(
	db *gorm.DB,
	gatewayService GatewayServiceInterface,
	budgetService BudgetServiceInterface,
	managementService ManagementServiceInterface,
	cryptoService CryptoServiceInterface,
) *MicrogatewayManagementServer {
	return &MicrogatewayManagementServer{
		db:                db,
		gatewayService:    gatewayService,
		budgetService:     budgetService,
		managementService: managementService,
		cryptoService:     cryptoService,
	}
}

// SetControlPayloadQueue sets the control payload queue for edge-to-control communication
func (s *MicrogatewayManagementServer) SetControlPayloadQueue(queue ControlPayloadQueueInterface) {
	s.controlPayloadQueue = queue
}

// SetStoreRequestBodies says whether the gateway keeps request bodies
// (ANALYTICS_STORE_REQUESTS), which LLMInfo reports to plugins.
func (s *MicrogatewayManagementServer) SetStoreRequestBodies(store bool) {
	s.storeRequestBodies = store
}

// SetLicensingService sets the licensing service for license info queries.
// It must be called before any plugin is started (see LicensingConfigured).
func (s *MicrogatewayManagementServer) SetLicensingService(svc LicensingServiceInterface) {
	s.licensingMu.Lock()
	defer s.licensingMu.Unlock()
	s.licensingService = svc
}

// LicensingConfigured reports whether the licensing service has been set.
// The plugin manager starts no plugin before it is (plugins.licensingGate):
// a plugin that asks for the license first is told "community", and
// Enterprise plugins exit on that.
func (s *MicrogatewayManagementServer) LicensingConfigured() bool {
	return s.licensing() != nil
}

func (s *MicrogatewayManagementServer) licensing() LicensingServiceInterface {
	s.licensingMu.RLock()
	defer s.licensingMu.RUnlock()
	return s.licensingService
}

// validatePluginScope validates that the calling plugin has the required scope
func (s *MicrogatewayManagementServer) validatePluginScope(ctx context.Context, pluginCtx *pb.PluginContext, requiredScope string) (*database.Plugin, error) {
	if pluginCtx == nil {
		return nil, status.Errorf(codes.InvalidArgument, "plugin context required")
	}

	pluginID := pluginCtx.PluginId
	// The request must name the plugin the brokered server serves: one plugin
	// cannot borrow another's identity and scopes. A call without that
	// binding (not through a plugin's broker) is refused.
	bound, ok := ctx.Value(plugins.BoundPluginIDKey).(uint32)
	if !ok {
		log.Warn().Uint32("claimed_plugin_id", pluginID).Msg("Plugin service call without a broker binding")
		return nil, status.Errorf(codes.PermissionDenied, "plugin service calls must come through the plugin's broker")
	}
	if bound != pluginID {
		log.Warn().Uint32("bound_plugin_id", bound).Uint32("claimed_plugin_id", pluginID).Msg("Plugin context names another plugin")
		return nil, status.Errorf(codes.PermissionDenied, "plugin context does not match the calling plugin")
	}
	if pluginID == 0 {
		return nil, status.Errorf(codes.Unauthenticated, "plugin authentication required")
	}

	// Load plugin from database
	var plugin database.Plugin
	if err := s.db.First(&plugin, pluginID).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			log.Error().Uint32("plugin_id", pluginID).Msg("Plugin not found during scope validation")
			return nil, status.Errorf(codes.Unauthenticated, "plugin not found")
		}
		log.Error().Err(err).Uint32("plugin_id", pluginID).Msg("Database error during scope validation")
		return nil, status.Errorf(codes.Internal, "authentication error")
	}

	// Check if plugin is active
	if !plugin.IsActive {
		log.Warn().Uint32("plugin_id", pluginID).Str("plugin_name", plugin.Name).Msg("Inactive plugin attempted service access")
		return nil, status.Errorf(codes.PermissionDenied, "plugin is not active")
	}

	// Check if plugin has service access authorized
	if !plugin.HasServiceAccess() {
		log.Warn().
			Uint32("plugin_id", pluginID).
			Str("plugin_name", plugin.Name).
			Msg("Plugin service access not authorized")
		return nil, status.Errorf(codes.PermissionDenied, "service access not authorized for plugin %s", plugin.Name)
	}

	// Check scope authorization
	if !plugin.HasServiceScope(requiredScope) {
		log.Warn().
			Uint32("plugin_id", pluginID).
			Str("plugin_name", plugin.Name).
			Str("required_scope", requiredScope).
			Strs("plugin_scopes", plugin.GetServiceScopes()).
			Msg("Plugin missing required scope")
		return nil, status.Errorf(codes.PermissionDenied, "insufficient scope: %s (plugin: %s)", requiredScope, plugin.Name)
	}

	log.Debug().
		Uint32("plugin_id", pluginID).
		Str("plugin_name", plugin.Name).
		Str("scope", requiredScope).
		Msg("Plugin scope validated successfully")

	return &plugin, nil
}

// LLM Management Operations

func (s *MicrogatewayManagementServer) ListLLMs(ctx context.Context, req *pb.ListLLMsRequest) (*pb.ListLLMsResponse, error) {
	_, err := s.validatePluginScope(ctx, req.Context, "llms.read")
	if err != nil {
		return nil, err
	}

	page := int(req.Page)
	if page <= 0 {
		page = 1
	}
	limit := int(req.Limit)
	if limit <= 0 {
		limit = 10
	}

	vendor := req.Vendor
	// Default to active LLMs if not specified
	isActive := true
	if req.IsActive != nil {
		isActive = *req.IsActive
	}

	llms, total, err := s.managementService.ListLLMs(page, limit, vendor, isActive)
	if err != nil {
		log.Error().Err(err).Msg("Failed to list LLMs")
		return nil, status.Errorf(codes.Internal, "failed to list LLMs: %v", err)
	}

	var pbLLMs []*pb.LLMInfo
	for _, llm := range llms {
		pbLLMs = append(pbLLMs, s.convertLLMToPB(&llm))
	}

	return &pb.ListLLMsResponse{
		Llms:       pbLLMs,
		TotalCount: total,
	}, nil
}

func (s *MicrogatewayManagementServer) GetLLM(ctx context.Context, req *pb.GetLLMRequest) (*pb.GetLLMResponse, error) {
	_, err := s.validatePluginScope(ctx, req.Context, "llms.read")
	if err != nil {
		return nil, err
	}

	llm, err := s.managementService.GetLLM(uint(req.LlmId))
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, status.Errorf(codes.NotFound, "LLM not found")
		}
		log.Error().Err(err).Uint32("llm_id", req.LlmId).Msg("Failed to get LLM")
		return nil, status.Errorf(codes.Internal, "failed to get LLM: %v", err)
	}

	return &pb.GetLLMResponse{
		Llm: s.convertLLMToPB(llm),
	}, nil
}

// App Management Operations

func (s *MicrogatewayManagementServer) ListApps(ctx context.Context, req *pb.ListAppsRequest) (*pb.ListAppsResponse, error) {
	_, err := s.validatePluginScope(ctx, req.Context, "apps.read")
	if err != nil {
		return nil, err
	}

	page := int(req.Page)
	if page <= 0 {
		page = 1
	}
	limit := int(req.Limit)
	if limit <= 0 {
		limit = 10
	}

	// Default to active apps if not specified
	isActive := true
	if req.IsActive != nil {
		isActive = *req.IsActive
	}

	apps, total, err := s.managementService.ListApps(page, limit, isActive)
	if err != nil {
		log.Error().Err(err).Msg("Failed to list apps")
		return nil, status.Errorf(codes.Internal, "failed to list apps: %v", err)
	}

	var pbApps []*pb.AppInfo
	for _, app := range apps {
		pbApps = append(pbApps, s.convertAppToPB(&app))
	}

	return &pb.ListAppsResponse{
		Apps:       pbApps,
		TotalCount: total,
	}, nil
}

func (s *MicrogatewayManagementServer) GetApp(ctx context.Context, req *pb.GetAppRequest) (*pb.GetAppResponse, error) {
	_, err := s.validatePluginScope(ctx, req.Context, "apps.read")
	if err != nil {
		return nil, err
	}

	app, err := s.managementService.GetApp(uint(req.AppId))
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, status.Errorf(codes.NotFound, "app not found")
		}
		log.Error().Err(err).Uint32("app_id", req.AppId).Msg("Failed to get app")
		return nil, status.Errorf(codes.Internal, "failed to get app: %v", err)
	}

	return &pb.GetAppResponse{
		App: s.convertAppToPB(app),
	}, nil
}

// StoreApp writes an App into the local gateway database using upsert semantics.
// This allows auth plugins to dynamically provision apps from the control plane
// without waiting for the periodic config sync.
func (s *MicrogatewayManagementServer) StoreApp(ctx context.Context, req *pb.StoreAppRequest) (*pb.StoreAppResponse, error) {
	_, err := s.validatePluginScope(ctx, req.Context, "apps.write")
	if err != nil {
		return nil, err
	}

	if req.AppId == 0 {
		return nil, status.Errorf(codes.InvalidArgument, "app_id is required")
	}

	err = s.db.Transaction(func(tx *gorm.DB) error {
		// Build App record from request
		app := &database.App{
			Model: gorm.Model{
				ID: uint(req.AppId),
			},
			Name:         req.Name,
			Description:  req.Description,
			OwnerEmail:   req.OwnerEmail,
			UserID:       uint(req.UserId),
			IsActive:     req.IsActive,
			MonthlyBudget: req.MonthlyBudget,
			BudgetPeriod: req.BudgetPeriod,
			RateLimitRPM: int(req.RateLimitRpm),
			Namespace:    req.Namespace,
		}

		// Handle budget start date
		if req.BudgetStartDate != "" {
			if startDate, parseErr := time.Parse(time.RFC3339, req.BudgetStartDate); parseErr == nil {
				app.BudgetStartDate = &startDate
			}
		}

		// Handle timestamps
		if req.CreatedAt != nil {
			app.CreatedAt = req.CreatedAt.AsTime()
		}
		if req.UpdatedAt != nil {
			app.UpdatedAt = req.UpdatedAt.AsTime()
		} else {
			app.UpdatedAt = time.Now()
		}

		// Handle metadata
		if req.Metadata != "" {
			app.Metadata = database.JSON(req.Metadata)
		}

		// The kind is the control plane's: a new App has none, a stored one
		// keeps it. Under another user a member App's key would become that
		// user's on the plugin's word, so it becomes nobody's, until the
		// control plane's next word on the App.
		if err := tx.Unscoped().Model(&database.App{}).Where("id = ? AND user_id <> ?", req.AppId, app.UserID).
			UpdateColumn("kind", "").Error; err != nil {
			return fmt.Errorf("failed to clear the app's kind: %w", err)
		}

		// The grants below are the plugin's, not those the control plane's
		// guardrail capability was attested for: the strictest applies, until
		// the control plane's next word on the App.
		app.CurrentGuardrailCapability = string(guardrails.CapabilityActing)

		// Upsert the app record. Unscoped: a config sync may have retired
		// (soft-deleted) the App; storing it brings it back.
		if upsertErr := tx.Unscoped().Where("id = ?", req.AppId).
			Assign(map[string]interface{}{
				"name":              app.Name,
				"description":       app.Description,
				"owner_email":       app.OwnerEmail,
				"user_id":           app.UserID,
				"is_active":         app.IsActive,
				"monthly_budget":    app.MonthlyBudget,
				"budget_start_date": app.BudgetStartDate,
				"budget_period":     app.BudgetPeriod,
				"rate_limit_rpm":    app.RateLimitRPM,
				"namespace":         app.Namespace,
				"metadata":          app.Metadata,
				"updated_at":        app.UpdatedAt,
				"deleted_at":        nil,

				"current_guardrail_capability": app.CurrentGuardrailCapability,
			}).
			FirstOrCreate(app).Error; upsertErr != nil {
			return fmt.Errorf("failed to upsert app: %w", upsertErr)
		}
		// No longer the App as the control plane sent it (storeApps).
		if err := tx.Where("app_id = ?", req.AppId).Delete(&database.SyncedAppFingerprint{}).Error; err != nil {
			return fmt.Errorf("failed to clear the app's fingerprint: %w", err)
		}

		// Rebuild LLM associations
		if clearErr := tx.Exec("DELETE FROM app_llms WHERE app_id = ?", req.AppId).Error; clearErr != nil {
			return fmt.Errorf("failed to clear app_llms: %w", clearErr)
		}
		for _, llmID := range req.LlmIds {
			if createErr := tx.Create(&database.AppLLM{
				AppID: uint(req.AppId), LLMID: uint(llmID), IsActive: true, CreatedAt: time.Now(),
			}).Error; createErr != nil {
				return fmt.Errorf("failed to create app_llm (app=%d, llm=%d): %w", req.AppId, llmID, createErr)
			}
		}

		// Rebuild Tool associations
		if clearErr := tx.Exec("DELETE FROM app_tools WHERE app_id = ?", req.AppId).Error; clearErr != nil {
			return fmt.Errorf("failed to clear app_tools: %w", clearErr)
		}
		for _, toolID := range req.ToolIds {
			if createErr := tx.Create(&database.AppTool{
				AppID: uint(req.AppId), ToolID: uint(toolID), CreatedAt: time.Now(),
			}).Error; createErr != nil {
				return fmt.Errorf("failed to create app_tool (app=%d, tool=%d): %w", req.AppId, toolID, createErr)
			}
		}

		// Rebuild Datasource associations
		if clearErr := tx.Exec("DELETE FROM app_datasources WHERE app_id = ?", req.AppId).Error; clearErr != nil {
			return fmt.Errorf("failed to clear app_datasources: %w", clearErr)
		}
		for _, dsID := range req.DatasourceIds {
			if createErr := tx.Create(&database.AppDatasource{
				AppID: uint(req.AppId), DatasourceID: uint(dsID), CreatedAt: time.Now(),
			}).Error; createErr != nil {
				return fmt.Errorf("failed to create app_datasource (app=%d, ds=%d): %w", req.AppId, dsID, createErr)
			}
		}

		log.Info().
			Uint32("app_id", req.AppId).
			Str("app_name", req.Name).
			Int("llm_count", len(req.LlmIds)).
			Int("tool_count", len(req.ToolIds)).
			Int("ds_count", len(req.DatasourceIds)).
			Msg("Stored App via plugin StoreApp")

		return nil
	})

	if err != nil {
		log.Error().Err(err).Uint32("app_id", req.AppId).Msg("StoreApp failed")
		return nil, status.Errorf(codes.Internal, "failed to store app: %v", err)
	}

	return &pb.StoreAppResponse{
		Success: true,
		Message: fmt.Sprintf("App %d stored successfully", req.AppId),
	}, nil
}

// Budget Operations

func (s *MicrogatewayManagementServer) GetBudgetStatus(ctx context.Context, req *pb.GetBudgetStatusRequest) (*pb.GetBudgetStatusResponse, error) {
	_, err := s.validatePluginScope(ctx, req.Context, "budget.read")
	if err != nil {
		return nil, err
	}

	// Budget service may not be available in CE edition
	if s.budgetService == nil {
		return nil, status.Errorf(codes.Unavailable, "budget service not available in this edition")
	}

	var llmID *uint
	if req.LlmId != nil {
		id := uint(*req.LlmId)
		llmID = &id
	}

	budgetStatus, err := s.budgetService.GetBudgetStatus(uint(req.AppId), llmID)
	if err != nil {
		log.Error().Err(err).Uint32("app_id", req.AppId).Msg("Failed to get budget status")
		return nil, status.Errorf(codes.Internal, "failed to get budget status: %v", err)
	}

	// Budget status may be nil in CE edition (CommunityBudgetService returns nil, nil)
	if budgetStatus == nil {
		return nil, status.Errorf(codes.Unavailable, "budget tracking not available in this edition")
	}

	var pbLLMID *uint32
	if budgetStatus.LLMID != nil {
		id := uint32(*budgetStatus.LLMID)
		pbLLMID = &id
	}

	return &pb.GetBudgetStatusResponse{
		AppId:           uint32(budgetStatus.AppID),
		LlmId:           pbLLMID,
		MonthlyBudget:   budgetStatus.MonthlyBudget,
		CurrentUsage:    budgetStatus.CurrentUsage,
		RemainingBudget: budgetStatus.RemainingBudget,
		TokensUsed:      budgetStatus.TokensUsed,
		RequestsCount:   int32(budgetStatus.RequestsCount),
		PeriodStart:     budgetStatus.PeriodStart.Unix(),
		PeriodEnd:       budgetStatus.PeriodEnd.Unix(),
		IsOverBudget:    budgetStatus.IsOverBudget,
		PercentageUsed:  budgetStatus.PercentageUsed,
	}, nil
}

// Model Price Operations

func (s *MicrogatewayManagementServer) ListModelPrices(ctx context.Context, req *pb.ListModelPricesRequest) (*pb.ListModelPricesResponse, error) {
	_, err := s.validatePluginScope(ctx, req.Context, "pricing.read")
	if err != nil {
		return nil, err
	}

	prices, err := s.managementService.ListModelPrices(req.Vendor)
	if err != nil {
		log.Error().Err(err).Str("vendor", req.Vendor).Msg("Failed to list model prices")
		return nil, status.Errorf(codes.Internal, "failed to list model prices: %v", err)
	}

	var pbPrices []*pb.ModelPriceInfo
	for _, price := range prices {
		pbPrices = append(pbPrices, s.convertModelPriceToPB(&price))
	}

	return &pb.ListModelPricesResponse{
		ModelPrices: pbPrices,
	}, nil
}

func (s *MicrogatewayManagementServer) GetModelPrice(ctx context.Context, req *pb.GetModelPriceRequest) (*pb.GetModelPriceResponse, error) {
	_, err := s.validatePluginScope(ctx, req.Context, "pricing.read")
	if err != nil {
		return nil, err
	}

	price, err := s.managementService.GetModelPrice(req.ModelName, req.Vendor)
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, status.Errorf(codes.NotFound, "model price not found")
		}
		log.Error().Err(err).Str("model", req.ModelName).Str("vendor", req.Vendor).Msg("Failed to get model price")
		return nil, status.Errorf(codes.Internal, "failed to get model price: %v", err)
	}

	return &pb.GetModelPriceResponse{
		ModelPrice: s.convertModelPriceToPB(price),
	}, nil
}

// Credential Operations

func (s *MicrogatewayManagementServer) ValidateCredential(ctx context.Context, req *pb.ValidateCredentialRequest) (*pb.ValidateCredentialResponse, error) {
	_, err := s.validatePluginScope(ctx, req.Context, "credentials.validate")
	if err != nil {
		return nil, err
	}

	credInterface, err := s.gatewayService.GetCredentialBySecret(req.Secret)
	if err != nil {
		// Don't expose details about why validation failed
		return &pb.ValidateCredentialResponse{
			Valid: false,
		}, nil
	}

	cred, ok := credInterface.(*database.Credential)
	if !ok {
		return &pb.ValidateCredentialResponse{
			Valid: false,
		}, nil
	}

	// Check if credential is active and not expired
	if !cred.IsActive {
		return &pb.ValidateCredentialResponse{
			Valid: false,
		}, nil
	}

	if cred.ExpiresAt != nil && cred.ExpiresAt.Before(time.Now()) {
		return &pb.ValidateCredentialResponse{
			Valid: false,
		}, nil
	}

	var expiresAt *int64
	if cred.ExpiresAt != nil {
		exp := cred.ExpiresAt.Unix()
		expiresAt = &exp
	}

	return &pb.ValidateCredentialResponse{
		Valid:        true,
		AppId:        uint32(cred.AppID),
		CredentialId: uint32(cred.ID),
		ExpiresAt:    expiresAt,
	}, nil
}

// Plugin KV Storage Operations

func (s *MicrogatewayManagementServer) WritePluginKV(ctx context.Context, req *pb.WritePluginKVRequest) (*pb.WritePluginKVResponse, error) {
	plugin, err := s.validatePluginScope(ctx, req.Context, "kv.readwrite")
	if err != nil {
		return nil, err
	}

	// Create namespaced key: plugin_<id>_<key>
	namespacedKey := fmt.Sprintf("plugin_%d_%s", plugin.ID, req.Key)

	// Extract optional expiration from request
	var expireAt *time.Time
	if req.GetExpireAt() != nil {
		expireTime := req.GetExpireAt().AsTime()
		expireAt = &expireTime
	}

	// Check if key exists
	var existing database.PluginKV
	created := s.db.Where("key = ?", namespacedKey).First(&existing).Error == gorm.ErrRecordNotFound

	// Upsert the key-value pair
	kv := database.PluginKV{
		Key:      namespacedKey,
		Value:    req.Value,
		PluginID: plugin.ID,
		ExpireAt: expireAt,
	}

	if created {
		if err := s.db.Create(&kv).Error; err != nil {
			log.Error().Err(err).Str("key", req.Key).Msg("Failed to write plugin KV")
			return nil, status.Errorf(codes.Internal, "failed to write KV data")
		}
	} else {
		if err := s.db.Model(&existing).Updates(map[string]interface{}{
			"value":      req.Value,
			"expire_at":  expireAt,
			"updated_at": time.Now(),
		}).Error; err != nil {
			log.Error().Err(err).Str("key", req.Key).Msg("Failed to update plugin KV")
			return nil, status.Errorf(codes.Internal, "failed to update KV data")
		}
	}

	return &pb.WritePluginKVResponse{
		Created: created,
	}, nil
}

func (s *MicrogatewayManagementServer) ReadPluginKV(ctx context.Context, req *pb.ReadPluginKVRequest) (*pb.ReadPluginKVResponse, error) {
	plugin, err := s.validatePluginScope(ctx, req.Context, "kv.readwrite")
	if err != nil {
		return nil, err
	}

	// Create namespaced key: plugin_<id>_<key>
	namespacedKey := fmt.Sprintf("plugin_%d_%s", plugin.ID, req.Key)

	var kv database.PluginKV
	if err := s.db.Where("key = ?", namespacedKey).First(&kv).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, status.Errorf(codes.NotFound, "key not found")
		}
		log.Error().Err(err).Str("key", req.Key).Msg("Failed to read plugin KV")
		return nil, status.Errorf(codes.Internal, "failed to read KV data")
	}

	// Check if entry has expired
	if kv.IsExpired() {
		return nil, status.Errorf(codes.NotFound, "key not found") // Return same error as not found for consistency
	}

	return &pb.ReadPluginKVResponse{
		Value: kv.Value,
	}, nil
}

func (s *MicrogatewayManagementServer) DeletePluginKV(ctx context.Context, req *pb.DeletePluginKVRequest) (*pb.DeletePluginKVResponse, error) {
	plugin, err := s.validatePluginScope(ctx, req.Context, "kv.readwrite")
	if err != nil {
		return nil, err
	}

	// Create namespaced key: plugin_<id>_<key>
	namespacedKey := fmt.Sprintf("plugin_%d_%s", plugin.ID, req.Key)

	result := s.db.Where("key = ?", namespacedKey).Delete(&database.PluginKV{})
	if result.Error != nil {
		log.Error().Err(result.Error).Str("key", req.Key).Msg("Failed to delete plugin KV")
		return nil, status.Errorf(codes.Internal, "failed to delete KV data")
	}

	return &pb.DeletePluginKVResponse{
		Deleted: result.RowsAffected > 0,
	}, nil
}

// Control Payload Queue Operations

// QueueControlPayload queues a payload for transmission to the AI Studio control plane
// This enables plugins running on edge (microgateway) instances to send data back to control
func (s *MicrogatewayManagementServer) QueueControlPayload(ctx context.Context, req *pb.QueueControlPayloadRequest) (*pb.QueueControlPayloadResponse, error) {
	// Validate plugin has control.send scope
	plugin, err := s.validatePluginScope(ctx, req.Context, "control.send")
	if err != nil {
		return nil, err
	}

	// Check if control payload queue is available
	if s.controlPayloadQueue == nil {
		log.Warn().
			Uint("plugin_id", plugin.ID).
			Str("plugin_name", plugin.Name).
			Msg("Control payload queue not available - edge mode may not be enabled")
		return &pb.QueueControlPayloadResponse{
			Success:      false,
			ErrorMessage: "control payload queue not available (edge mode may not be enabled)",
			PendingCount: 0,
		}, nil
	}

	// Queue the payload
	err = s.controlPayloadQueue.QueuePayload(
		plugin.ID,
		req.Payload,
		req.CorrelationId,
		req.Metadata,
	)
	if err != nil {
		log.Error().
			Err(err).
			Uint("plugin_id", plugin.ID).
			Str("plugin_name", plugin.Name).
			Int("payload_size", len(req.Payload)).
			Msg("Failed to queue control payload")
		return &pb.QueueControlPayloadResponse{
			Success:      false,
			ErrorMessage: err.Error(),
			PendingCount: s.controlPayloadQueue.GetPendingCount(),
		}, nil
	}

	pendingCount := s.controlPayloadQueue.GetPendingCount()

	log.Debug().
		Uint("plugin_id", plugin.ID).
		Str("plugin_name", plugin.Name).
		Int("payload_size", len(req.Payload)).
		Str("correlation_id", req.CorrelationId).
		Int64("pending_count", pendingCount).
		Msg("Control payload queued successfully")

	return &pb.QueueControlPayloadResponse{
		Success:      true,
		PendingCount: pendingCount,
	}, nil
}

// GetLicenseInfo returns license information for plugins to check enterprise features
// This is a special RPC that doesn't require scope validation - all plugins can check license status
func (s *MicrogatewayManagementServer) GetLicenseInfo(ctx context.Context, req *pb.GetLicenseInfoRequest) (*pb.GetLicenseInfoResponse, error) {
	// Validate that we have a valid plugin context (but no scope required)
	if req.Context == nil || req.Context.PluginId == 0 {
		return nil, status.Errorf(codes.InvalidArgument, "plugin context required")
	}

	// If no licensing service is configured, we're in community mode
	licensingService := s.licensing()
	if licensingService == nil {
		log.Debug().
			Uint32("plugin_id", req.Context.PluginId).
			Msg("GetLicenseInfo called but no licensing service configured (community mode)")
		return &pb.GetLicenseInfoResponse{
			LicenseValid:   true, // Community is always "valid"
			DaysRemaining:  -1,   // -1 means never expires
			LicenseType:    "community",
			Entitlements:   []string{},
			Organization:   "",
			ExpiresAt:      nil,
		}, nil
	}

	// Get license info from the licensing service
	isValid := licensingService.IsValid()
	daysLeft := licensingService.DaysLeft()

	// Build response for enterprise mode
	resp := &pb.GetLicenseInfoResponse{
		LicenseValid:   isValid,
		DaysRemaining:  int32(daysLeft),
		LicenseType:    "enterprise",
		Entitlements:   []string{"advanced-llm-cache"}, // Enterprise features
		Organization:   "",                              // Not currently exposed by licensing service
		ExpiresAt:      nil,                             // Could be calculated from daysLeft if needed
	}

	log.Debug().
		Uint32("plugin_id", req.Context.PluginId).
		Bool("license_valid", resp.LicenseValid).
		Int32("days_remaining", resp.DaysRemaining).
		Str("license_type", resp.LicenseType).
		Msg("GetLicenseInfo called by plugin")

	return resp, nil
}

// Helper conversion functions

func (s *MicrogatewayManagementServer) convertLLMToPB(llm *database.LLM) *pb.LLMInfo {
	var allowedModels []string
	if llm.AllowedModels != nil {
		json.Unmarshal(llm.AllowedModels, &allowedModels)
	}

	var monthlyBudget *float64
	if amount := edgeBudgetDetails.of(models.BudgetScopeLLM, llm.ID).amount(llm.MonthlyBudget); amount > 0 {
		monthlyBudget = &amount
	}

	// The same test as models.LLM.HasRequestFilters, which the proxy uses
	hasRequestFilters := false
	for _, f := range llm.Filters {
		if !f.ResponseFilter {
			hasRequestFilters = true
			break
		}
	}

	return &pb.LLMInfo{
		Id:                uint32(llm.ID),
		Name:              llm.Name,
		Vendor:            llm.Vendor,
		Slug:              llm.Slug,
		Endpoint:          llm.Endpoint,
		HasApiKey:         llm.APIKeyEncrypted != "",
		DefaultModel:      llm.DefaultModel,
		AllowedModels:     allowedModels,
		IsActive:          llm.IsActive,
		MaxTokens:         int32(llm.MaxTokens),
		TimeoutSeconds:    int32(llm.TimeoutSeconds),
		RetryCount:        int32(llm.RetryCount),
		MonthlyBudget:     monthlyBudget,
		RateLimitRpm:      int32(llm.RateLimitRPM),
		CreatedAt:         timestamppb.New(llm.CreatedAt),
		UpdatedAt:         timestamppb.New(llm.UpdatedAt),
		HasRequestFilters: proto.Bool(hasRequestFilters),
		// Bodies are kept only when the gateway stores them and the LLM
		// does not opt out, as in the analytics handler.
		StoresRequestBodies: proto.Bool(s.storeRequestBodies && !llm.DontLogBodies),
	}
}

func (s *MicrogatewayManagementServer) convertAppToPB(app *database.App) *pb.AppInfo {
	var allowedIPs []string
	if app.AllowedIPs != nil {
		json.Unmarshal(app.AllowedIPs, &allowedIPs)
	}

	// Convert metadata to JSON string
	var metadataJSON string
	if app.Metadata != nil && len(app.Metadata) > 0 {
		metadataJSON = string(app.Metadata)
	}

	return &pb.AppInfo{
		Id:             uint32(app.ID),
		Name:           app.Name,
		Description:    app.Description,
		OwnerEmail:     app.OwnerEmail,
		IsActive:       app.IsActive,
		MonthlyBudget:  edgeBudgetDetails.ofApp(app.ID).amount(app.MonthlyBudget),
		BudgetResetDay: int32(app.BudgetResetDay),
		RateLimitRpm:   int32(app.RateLimitRPM),
		AllowedIps:     allowedIPs,
		Metadata:       metadataJSON,
		CreatedAt:      timestamppb.New(app.CreatedAt),
		UpdatedAt:      timestamppb.New(app.UpdatedAt),
	}
}

func (s *MicrogatewayManagementServer) convertModelPriceToPB(price *database.ModelPrice) *pb.ModelPriceInfo {
	return &pb.ModelPriceInfo{
		Id:           uint32(price.ID),
		Vendor:       price.Vendor,
		ModelName:    price.ModelName,
		Cpt:          price.CPT,
		Cpit:         price.CPIT,
		CacheWritePt: price.CacheWritePT,
		CacheReadPt:  price.CacheReadPT,
		Currency:     price.Currency,
		CreatedAt:    timestamppb.New(price.CreatedAt),
		UpdatedAt:    timestamppb.New(price.UpdatedAt),
		CacheWrite_1HPt: price.CacheWrite1hPT,
	}
}
