// internal/services/gateway_adapter.go
package services

import (
	"context"
	"errors"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	"github.com/TykTechnologies/midsommar/v2/pkg/lrucache"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/universalclient"
	"github.com/rs/zerolog/log"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// GatewayServiceAdapter adapts our DatabaseGatewayService to implement services.ServiceInterface
type GatewayServiceAdapter struct {
	gatewayService GatewayServiceInterface
	management     ManagementServiceInterface
	analytics      AnalyticsServiceInterface
	db             *gorm.DB // Direct DB access for tool/datasource/OAuth queries

	// Cache for ephemeral plugin auth credentials (not stored in DB)
	pluginAuthCredentials sync.Map // credID (int) -> *models.Credential
	crypto         CryptoServiceInterface
	filterService  FilterServiceInterface
	pluginService  PluginServiceInterface
	pluginManager  PluginManagerInterface

	// modelPrices caches GetModelPriceByModelNameAndVendor per vendor and
	// model name until the configuration changes.
	modelPrices *database.GenCache[string, models.ModelPrice]
	// accessTokensPresent caches whether the edge holds any OAuth access
	// tokens. The proxy tries every Bearer credential as an OAuth token
	// first, and most edges hold none.
	accessTokensPresent *database.GenCache[struct{}, bool]
	// accessTokens looks up, on the control plane, access tokens minted
	// after the edge's last snapshot (SetAccessTokenResolver); nil off an
	// edge.
	accessTokens *accessTokenLookup
	// userEntitlements holds the token user links and their users'
	// entitlements (SetUserEntitlements); nil answers delegated requests 503.
	userEntitlements *TokenBindingStore

	// nativeStore is the edge's native API resource ledger (message
	// batches), set by server.New; nil leaves native operations off (501).
	nativeStore services.NativeResourceStore

	// llmBudget checks an LLM's own budget for a guardrail judge call.
	llmBudget LLMBudgetChecker

	// projects is the projects request path (EdgeProjects); nil: none.
	projects projects.Service
}

// SetProjects sets the projects request path (EdgeProjects). Call it before
// the gateway serves requests.
func (a *GatewayServiceAdapter) SetProjects(p projects.Service) {
	a.projects = p
}

// ProjectsService returns the projects request path, or nil. The proxy
// finds it through this method (see proxy.projectsOf): X-Tyk-Project,
// personal keys and require_project on this edge.
func (a *GatewayServiceAdapter) ProjectsService() projects.Service {
	return a.projects
}

// SetNativeResourceStore sets the edge's native API resource ledger. Call it
// before the gateway serves requests.
func (a *GatewayServiceAdapter) SetNativeResourceStore(store services.NativeResourceStore) {
	a.nativeStore = store
}

// NativeResourceStore returns the edge's native API resource ledger, or nil.
// The proxy finds it through this method (see proxy.nativeStoreOf).
func (a *GatewayServiceAdapter) NativeResourceStore() services.NativeResourceStore {
	return a.nativeStore
}

// NewGatewayServiceAdapter creates a new adapter that implements services.ServiceInterface
// The optional db parameter provides direct DB access for tool/datasource/OAuth queries.
func NewGatewayServiceAdapter(
	gatewayService GatewayServiceInterface,
	management ManagementServiceInterface,
	analytics AnalyticsServiceInterface,
	crypto CryptoServiceInterface,
	filterService FilterServiceInterface,
	pluginService PluginServiceInterface,
	pluginManager PluginManagerInterface,
	db ...*gorm.DB,
) services.ServiceInterface {
	adapter := &GatewayServiceAdapter{
		gatewayService: gatewayService,
		management:     management,
		analytics:      analytics,
		crypto:         crypto,
		filterService:  filterService,
		pluginService:  pluginService,
		pluginManager:  pluginManager,

		modelPrices:         database.NewGenCache[string, models.ModelPrice](),
		accessTokensPresent: database.NewGenCache[struct{}, bool](),
	}

	// Optional DB parameter for tool/datasource/OAuth queries
	if len(db) > 0 && db[0] != nil {
		adapter.db = db[0]
	}
	
	log.Debug().Msg("GatewayServiceAdapter created - testing LLM loading...")
	
	// Test LLM loading immediately to debug
	llms, err := adapter.GetActiveLLMs()
	if err != nil {
		log.Error().Err(err).Msg("Failed to load LLMs in adapter creation")
	} else {
		log.Debug().Int("llm_count", len(llms)).Msg("LLMs loaded successfully in adapter")
		for i, llm := range llms {
			log.Debug().Int("index", i).Uint("llm_id", llm.ID).Str("name", llm.Name).Str("vendor", string(llm.Vendor)).Msg("LLM loaded")
		}
	}
	
	return adapter
}

// GetActiveLLMs returns all active LLMs
func (a *GatewayServiceAdapter) GetActiveLLMs() ([]models.LLM, error) {
	log.Debug().Msg("GatewayServiceAdapter.GetActiveLLMs() called by AI Gateway")
	
	llmInterfaces, err := a.gatewayService.GetActiveLLMs()
	if err != nil {
		log.Error().Err(err).Msg("Failed to get active LLMs from gateway service")
		return nil, err
	}

	// Convert from interface{} to models.LLM
	llms := make([]models.LLM, len(llmInterfaces))
	for i, llmInterface := range llmInterfaces {
		if dbLLM, ok := llmInterface.(*database.LLM); ok {
			llm := a.convertDatabaseLLMToModel(dbLLM)
			llms[i] = llm
		} else {
			return nil, fmt.Errorf("unexpected LLM type at index %d", i)
		}
	}

	log.Debug().Int("llm_count", len(llms)).Msg("Successfully retrieved active LLMs for AI Gateway")
	return llms, nil
}

// LLMBudgetChecker is a budget service that can check an LLM's own budget
// (DatabaseBudgetService). The edge's other budget services enforce no
// budgets at all.
type LLMBudgetChecker interface {
	CheckLLMBudget(llmID uint) error
}

// SetLLMBudgetChecker sets how CheckLLMBudget checks an LLM's budget; nil, or
// a budget service that cannot, enforces none (as for every other call).
func (a *GatewayServiceAdapter) SetLLMBudgetChecker(c LLMBudgetChecker) {
	a.llmBudget = c
}

// CheckLLMBudget reports whether llm's own budget allows another call made on
// the gateway's own account (a guardrail's judge; scripting.LLMBudgetChecker).
func (a *GatewayServiceAdapter) CheckLLMBudget(llm *models.LLM) error {
	if a.llmBudget == nil || llm == nil {
		return nil
	}
	return a.llmBudget.CheckLLMBudget(llm.ID)
}

// GetLLMByID returns an LLM by its ID
func (a *GatewayServiceAdapter) GetLLMByID(id uint) (*models.LLM, error) {
	dbLLM, err := a.management.GetLLM(id)
	if err != nil {
		return nil, err
	}

	llm := a.convertDatabaseLLMToModel(dbLLM)
	return &llm, nil
}

// GetLLMSettingsByID returns LLM settings (not implemented for now)
func (a *GatewayServiceAdapter) GetLLMSettingsByID(id uint) (*models.LLMSettings, error) {
	return nil, fmt.Errorf("LLM settings not implemented in microgateway")
}

// GetActiveDatasources returns active datasources from local SQLite
func (a *GatewayServiceAdapter) GetActiveDatasources() ([]models.Datasource, error) {
	if a.db == nil {
		return []models.Datasource{}, nil
	}

	var dbDatasources []database.Datasource
	if err := a.db.Where("active = ?", true).Find(&dbDatasources).Error; err != nil {
		return nil, fmt.Errorf("failed to get active datasources: %w", err)
	}

	result := make([]models.Datasource, len(dbDatasources))
	for i := range dbDatasources {
		result[i] = a.convertDatabaseDatasourceToModel(&dbDatasources[i])
	}

	log.Debug().Int("count", len(result)).Msg("GetActiveDatasources: returned datasources from edge SQLite")
	return result, nil
}

// GetDatasourceByID returns a datasource by ID from local SQLite
func (a *GatewayServiceAdapter) GetDatasourceByID(id uint) (*models.Datasource, error) {
	if a.db == nil {
		return nil, fmt.Errorf("datasource with ID %d not found (no DB)", id)
	}

	var dbDS database.Datasource
	if err := a.db.Where("id = ? AND active = ?", id, true).First(&dbDS).Error; err != nil {
		return nil, fmt.Errorf("datasource with ID %d not found: %w", id, err)
	}

	ds := a.convertDatabaseDatasourceToModel(&dbDS)
	return &ds, nil
}

// GetCredentialBySecret validates API tokens and returns credential info.
// This method is called by the AI Gateway during credential validation. Auth
// plugins are not consulted here: the gateway asks them first, through its
// CustomAuth hook, for endpoints that have any.
func (a *GatewayServiceAdapter) GetCredentialBySecret(secret string) (*models.Credential, error) {
	return a.GetCredentialBySecretContext(context.Background(), secret)
}

// GetCredentialBySecretContext is GetCredentialBySecret with the request's
// context (coresvc.CredentialBySecretContext), which the proxy passes: an
// on-demand validation with the hub then joins the request's trace.
func (a *GatewayServiceAdapter) GetCredentialBySecretContext(ctx context.Context, secret string) (*models.Credential, error) {
	secretPrefix := secret
	if len(secret) > 8 {
		secretPrefix = secret[:8]
	}
	log.Debug().Str("secret_prefix", secretPrefix).Str("gateway_type", fmt.Sprintf("%T", a.gatewayService)).Msg("GatewayServiceAdapter.GetCredentialBySecret() called by AI Gateway")
	
	return a.tryRegularTokenValidation(ctx, secret)
}

// tryRegularTokenValidation performs standard microgateway token validation
func (a *GatewayServiceAdapter) tryRegularTokenValidation(ctx context.Context, secret string) (*models.Credential, error) {
	// Handle DatabaseGatewayService (standalone/control mode)
	if gatewayService, ok := a.gatewayService.(*DatabaseGatewayService); ok {
		log.Debug().Msg("Using DatabaseGatewayService for regular token validation")
		
		tokenResult, err := gatewayService.ValidateAPIToken(secret)
		if err == nil {
			// Regular token validation succeeded
			log.Debug().Uint("token_id", tokenResult.TokenID).Str("token_name", tokenResult.TokenName).Uint("app_id", tokenResult.AppID).Msg("Regular token validated successfully")

			return &models.Credential{
				ID:     tokenResult.TokenID,
				KeyID:  tokenResult.TokenName,
				Secret: secret,
				Active: true,
			}, nil
		}
		
		log.Debug().Err(err).Msg("Regular token validation failed")
		return nil, fmt.Errorf("invalid token: %w", err)
	}

	// Handle HybridGatewayService (edge mode with on-demand token validation)
	if hybridService, ok := a.gatewayService.(*HybridGatewayService); ok {
		log.Debug().Msg("Using HybridGatewayService for on-demand token validation")
		
		tokenResult, err := hybridService.ValidateAPITokenContext(ctx, secret)
		if err == nil && tokenResult.PersonalUserID != 0 {
			// A personal project key: the gateway resolves it to one of the
			// user's project Apps (EdgeProjects), never by credential id.
			cred := tokenResult.PersonalCredential()
			cred.Secret = secret
			return cred, nil
		}
		if err == nil {
			// On-demand token validation succeeded
			log.Debug().Uint("token_id", tokenResult.TokenID).Str("token_name", tokenResult.TokenName).Uint("app_id", tokenResult.AppID).Msg("On-demand token validated successfully")

			return &models.Credential{
				ID:     tokenResult.TokenID,
				KeyID:  tokenResult.TokenName,
				Secret: secret,
				Active: true,
			}, nil
		}
		
		log.Debug().Err(err).Msg("HybridGatewayService token validation failed")
		return nil, fmt.Errorf("invalid token: %w", err)
	}

	// Handle HubSpokeGatewayService (legacy - should not be used anymore)
	if hubSpokeService, ok := a.gatewayService.(*HubSpokeGatewayService); ok {
		log.Debug().Msg("Using HubSpokeGatewayService for regular token validation")
		
		tokenResult, err := hubSpokeService.ValidateAPIToken(secret)
		if err == nil {
			// Regular token validation succeeded
			log.Debug().Uint("token_id", tokenResult.TokenID).Str("token_name", tokenResult.TokenName).Uint("app_id", tokenResult.AppID).Msg("Regular token validated successfully")

			return &models.Credential{
				ID:     tokenResult.TokenID,
				KeyID:  tokenResult.TokenName,
				Secret: secret,
				Active: true,
			}, nil
		}
		
		log.Debug().Err(err).Msg("HubSpokeGatewayService token validation failed")
		return nil, fmt.Errorf("invalid token: %w", err)
	}

	log.Error().Msg("Gateway service type not supported for token validation")
	return nil, fmt.Errorf("gateway service type not supported for token validation")
}

// AuthenticateUser authenticates a user (not implemented for microgateway)
func (a *GatewayServiceAdapter) AuthenticateUser(email, password string) (*models.User, error) {
	return nil, fmt.Errorf("user authentication not supported in microgateway")
}

// GetUserByAPIKey returns a user by API key (not implemented)
func (a *GatewayServiceAdapter) GetUserByAPIKey(apiKey string) (*models.User, error) {
	return nil, fmt.Errorf("user API key authentication not supported in microgateway")
}

// GetUserByEmail returns a user by email (not implemented)
func (a *GatewayServiceAdapter) GetUserByEmail(email string) (*models.User, error) {
	return nil, fmt.Errorf("user lookup by email not supported in microgateway")
}

// GetUserByID returns a user by ID (simplified implementation)
func (a *GatewayServiceAdapter) GetUserByID(id uint, preload ...string) (*models.User, error) {
	// Return a basic user for compatibility
	return &models.User{
		ID:    id,
		Email: fmt.Sprintf("user%d@microgateway.local", id),
		Name:  fmt.Sprintf("User %d", id),
	}, nil
}

// AddUserToGroup adds a user to a group (not implemented)
func (a *GatewayServiceAdapter) AddUserToGroup(userID, groupID uint) error {
	return fmt.Errorf("user group management not supported in microgateway")
}

// SetAccessTokenResolver has GetValidAccessTokenByToken ask the control
// plane about minted access tokens this edge does not hold (C-H1). It needs
// the adapter's database, where the answers are stored.
func (a *GatewayServiceAdapter) SetAccessTokenResolver(r AccessTokenResolver) {
	if a.db == nil || r == nil {
		return
	}
	a.accessTokens = newAccessTokenLookup(r, a.db)
}

// GetValidAccessTokenByToken validates an OAuth access token from local SQLite
// Uses SHA-256 hash for O(1) indexed lookup instead of iterating all tokens
func (a *GatewayServiceAdapter) GetValidAccessTokenByToken(token string) (*models.AccessToken, error) {
	if a.db == nil {
		return nil, fmt.Errorf("OAuth access tokens not available (no DB)")
	}

	// Most edges hold no OAuth tokens: skip the per-token lookup then. Only
	// the config sync and the control plane lookup below write
	// access_tokens, and they invalidate this answer.
	present, err := a.accessTokensPresent.Load(struct{}{}, func() (bool, error) {
		var ids []uint
		err := a.db.Model(&database.AccessTokenEdge{}).Limit(1).Pluck("id", &ids).Error
		return len(ids) > 0, err
	})

	// Compute SHA-256 hash of the presented token for indexed lookup
	tokenHash := accessTokenHash(token)

	// Direct indexed lookup by hash (O(1) instead of scanning all tokens)
	var dbToken database.AccessTokenEdge
	found, missing := false, true
	if err != nil || present {
		readErr := a.db.Where("token_hash = ?", tokenHash).First(&dbToken).Error
		found, missing = readErr == nil, errors.Is(readErr, gorm.ErrRecordNotFound)
	}
	// An access token's expiry never moves, so the control plane has nothing
	// to add: with it down, asking would turn this refusal into a 503.
	if found && !dbToken.ExpiresAt.After(time.Now()) {
		return nil, errAccessTokenKnownBad
	}
	// Asked after the row is read, so that a revocation is never missed.
	if revokedTokens.has(tokenHash) {
		return nil, errAccessTokenKnownBad
	}
	// Once per event stream: a revocation before it opened may be missed.
	if found && a.accessTokens != nil && !a.accessTokens.confirm(tokenHash, dbToken.ExpiresAt) {
		if a.accessTokens.knownMissing(tokenHash) {
			return nil, errAccessTokenKnownBad
		}
		// Its App or user may be why: not a verdict on the token.
		return nil, errAccessTokenInvalid
	}
	if !found {
		// A token minted after this edge's last snapshot is not here yet:
		// ask the control plane. Only minted tokens are asked about, so app
		// keys presented as Bearer credentials cost no round trip.
		minted := strings.HasPrefix(token, services.AccessTokenPrefix)
		if a.accessTokens == nil || !minted {
			if minted || !missing {
				// It may arrive with the next snapshot, or its row could
				// not be read.
				return nil, errAccessTokenInvalid
			}
			return nil, errAccessTokenKnownBad
		}
		row, err := a.accessTokens.lookup(tokenHash)
		if err != nil {
			return nil, err
		}
		dbToken = *row
	}

	at := &models.AccessToken{
		Token:     token,
		ClientID:  dbToken.ClientID,
		UserID:    dbToken.UserID,
		Scope:     dbToken.Scope,
		ExpiresAt: dbToken.ExpiresAt,
		Grant:     dbToken.Grant,
		Identity:  dbToken.Identity,
	}
	b := dbToken.SignIn
	binding := models.SignInBinding{AgentType: b.AgentType, PolicyID: b.PolicyID, PolicyVersion: b.PolicyVersion, PolicyChecksum: b.PolicyChecksum}
	if b.ProjectID != 0 {
		projectID := b.ProjectID
		binding.ProjectID = &projectID
	}
	if binding.IsSet() { // the one presence rule, as the hub's codec
		at.SignInBinding = binding
	}
	// A zero AppID means the control plane sent no app binding. Leave it nil so
	// the gateway's credential validator fails the token closed, rather than
	// resolving app 0.
	if dbToken.AppID != 0 {
		appID := dbToken.AppID
		at.AppID = &appID
	}
	at.ID = dbToken.ID
	return at, nil
}

// GetOAuthClient returns an OAuth client from local SQLite
func (a *GatewayServiceAdapter) GetOAuthClient(clientID string) (*models.OAuthClient, error) {
	if a.db == nil {
		return nil, fmt.Errorf("OAuth clients not available (no DB)")
	}

	var dbClient database.OAuthClientEdge
	if err := a.db.Where("client_id = ?", clientID).First(&dbClient).Error; err != nil {
		return nil, fmt.Errorf("OAuth client not found: %w", err)
	}

	userID := dbClient.UserID
	return &models.OAuthClient{
		ClientID:     dbClient.ClientID,
		ClientSecret: dbClient.ClientSecret, // bcrypt hash
		ClientName:   dbClient.ClientName,
		RedirectURIs: dbClient.RedirectURIs,
		UserID:       &userID,
		Scope:        dbClient.Scope,
	}, nil
}

// GetAppByCredentialID returns an app by credential ID
// NOTE: In our token-only system, the "credential ID" is actually a token ID from our credential
func (a *GatewayServiceAdapter) GetAppByID(id uint) (*models.App, error) {
	log.Debug().Uint("app_id", id).Msg("GatewayServiceAdapter.GetAppByID() called")

	// Delegate to the underlying gateway service
	appInterface, err := a.gatewayService.GetAppByID(id)
	if err != nil {
		return nil, err
	}

	// Convert to *models.App
	if app, ok := appInterface.(*database.App); ok {
		convertedApp := a.convertDatabaseAppToModel(app)
		return &convertedApp, nil
	}

	return nil, fmt.Errorf("unexpected app type returned from gateway service")
}

// GetAppProject reads an App with only what the project rules need (its
// id, project and whether it is a member App), in one narrow SELECT: the
// custom endpoints check it on every request. A deleted or unknown App is
// gorm.ErrRecordNotFound.
func (a *GatewayServiceAdapter) GetAppProject(ctx context.Context, id uint) (*models.App, error) {
	if a.db == nil {
		return nil, fmt.Errorf("no database to read App %d from", id)
	}
	var row database.App
	if err := a.db.WithContext(ctx).Select("id", "project_id", "managed_by_project").Where("id = ?", id).First(&row).Error; err != nil {
		return nil, err
	}
	app := &models.App{ID: row.ID, ManagedByProject: row.ManagedByProject}
	if row.ProjectID != 0 {
		pid := row.ProjectID
		app.ProjectID = &pid
	}
	return app, nil
}

func (a *GatewayServiceAdapter) GetAppByCredentialID(credID uint) (*models.App, error) {
	log.Debug().Uint("credential_id", credID).Msg("GatewayServiceAdapter.GetAppByCredentialID() called by AI Gateway")
	
	// Check if this is a plugin auth credential (negative ID)
	// Negative IDs indicate ephemeral credentials from auth plugins
	if int(credID) < 0 {
		log.Debug().Int("cred_id", int(credID)).Msg("Plugin auth credential detected (negative ID)")

		// Retrieve credential from cache
		credInterface, ok := a.pluginAuthCredentials.Load(int(credID))
		if !ok {
			return nil, fmt.Errorf("plugin auth credential %d not found in cache (may have expired)", int(credID))
		}

		cred, ok := credInterface.(*models.Credential)
		if !ok {
			return nil, fmt.Errorf("invalid credential type in cache")
		}

		// Parse KeyID to extract LLM ID and App ID
		// Format: "plugin-auth-llm-{llmID}-app-{appID}"
		if !strings.HasPrefix(cred.KeyID, "plugin-auth-llm-") {
			return nil, fmt.Errorf("invalid plugin auth KeyID format: %s", cred.KeyID)
		}

		parts := strings.Split(cred.KeyID, "-")
		if len(parts) != 6 || parts[0] != "plugin" || parts[1] != "auth" || parts[2] != "llm" || parts[4] != "app" {
			return nil, fmt.Errorf("invalid plugin auth KeyID structure: %s (expected: plugin-auth-llm-{llmID}-app-{appID})", cred.KeyID)
		}

		llmID, err := strconv.ParseUint(parts[3], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("failed to parse LLM ID from KeyID '%s': %w", cred.KeyID, err)
		}

		appID, err := strconv.ParseUint(parts[5], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("failed to parse App ID from KeyID '%s': %w", cred.KeyID, err)
		}

		log.Debug().
			Uint("llm_id", uint(llmID)).
			Uint("app_id", uint(appID)).
			Str("key_id", cred.KeyID).
			Msg("Parsed plugin auth credential - using App ID from auth plugin")

		// Get the LLM
		dbLLM, err := a.management.GetLLM(uint(llmID))
		if err != nil {
			return nil, fmt.Errorf("failed to get LLM %d for plugin auth: %w", llmID, err)
		}

		llm := a.convertDatabaseLLMToModel(dbLLM)

		// Return app with the REAL AppID from auth plugin (no hardcoding, no fallback)
		return &models.App{
			ID:       uint(appID),
			Name:     fmt.Sprintf("Plugin Auth App %d (LLM %d)", appID, llmID),
			IsActive: true, // an auth plugin vouched for this request; there is no stored switch to consult
			LLMs:     []models.LLM{llm},
		}, nil
	}
	
	// Since we're using token-only auth, the credID is actually a token ID
	// We need to get the app ID from the token record, not from credentials table
	if gatewayService, ok := a.gatewayService.(*DatabaseGatewayService); ok {
		log.Debug().Msg("Looking up app by token ID (credential ID) using DatabaseGatewayService")
		
		app, err := gatewayService.GetAppByTokenID(credID)
		if err != nil {
			log.Error().Err(err).Uint("token_id", credID).Msg("Failed to get app by token ID")
			return nil, fmt.Errorf("app not found for token ID %d: %w", credID, err)
		}

		modelApp := a.convertDatabaseAppToModel(app)
		log.Debug().Uint("app_id", modelApp.ID).Str("app_name", modelApp.Name).Msg("Successfully retrieved app for token")
		return &modelApp, nil
	}

	// Handle HybridGatewayService (edge mode)
	if hybridService, ok := a.gatewayService.(*HybridGatewayService); ok {
		log.Debug().Uint("credential_id", credID).Msg("Looking up app by token ID (credential ID) using HybridGatewayService")
		
		app, err := hybridService.GetAppByTokenID(credID)
		if err != nil {
			log.Error().Err(err).Uint("token_id", credID).Msg("Failed to get app by token ID via HybridGatewayService")
			return nil, fmt.Errorf("app not found for token ID %d: %w", credID, err)
		}

		modelApp := a.convertDatabaseAppToModel(app)
		log.Debug().Uint("app_id", modelApp.ID).Str("app_name", modelApp.Name).Int("llm_count", len(modelApp.LLMs)).Msg("Successfully retrieved app with LLM relationships via HybridGatewayService")
		return &modelApp, nil
	}

	// Handle HubSpokeGatewayService (legacy - should not be used anymore)
	if hubSpokeService, ok := a.gatewayService.(*HubSpokeGatewayService); ok {
		log.Debug().Uint("credential_id", credID).Msg("Looking up app by token ID (credential ID) using HubSpokeGatewayService")
		
		app, err := hubSpokeService.GetAppByTokenID(credID)
		if err != nil {
			log.Error().Err(err).Uint("token_id", credID).Msg("Failed to get app by token ID via HubSpokeGatewayService")
			return nil, fmt.Errorf("app not found for token ID %d: %w", credID, err)
		}

		modelApp := a.convertDatabaseAppToModel(app)
		log.Debug().Uint("app_id", modelApp.ID).Str("app_name", modelApp.Name).Msg("Successfully retrieved app for token via HubSpokeGatewayService")
		return &modelApp, nil
	}

	log.Error().Uint("credential_id", credID).Msg("Gateway service type not supported")
	return nil, fmt.Errorf("gateway service type not supported for app lookup")
}

// GetToolByID returns a tool by ID from local SQLite
func (a *GatewayServiceAdapter) GetToolByID(id uint) (*models.Tool, error) {
	if a.db == nil {
		return nil, fmt.Errorf("tool with ID %d not found (no DB)", id)
	}

	var dbTool database.Tool
	if err := a.db.Where("id = ? AND active = ?", id, true).
		Preload("Filters").First(&dbTool).Error; err != nil {
		return nil, fmt.Errorf("tool with ID %d not found: %w", id, err)
	}

	tool := a.convertDatabaseToolToModel(&dbTool)
	return &tool, nil
}

// GetToolBySlug returns a tool by slug from local SQLite
func (a *GatewayServiceAdapter) GetToolBySlug(slug string) (*models.Tool, error) {
	if a.db == nil {
		return nil, fmt.Errorf("tool with slug %s not found (no DB)", slug)
	}

	var dbTool database.Tool
	if err := a.db.Where("slug = ? AND active = ?", slug, true).
		Preload("Filters").First(&dbTool).Error; err != nil {
		return nil, fmt.Errorf("tool with slug %s not found: %w", slug, err)
	}

	tool := a.convertDatabaseToolToModel(&dbTool)
	return &tool, nil
}

// CallToolOperation executes a tool operation using the universalclient
func (a *GatewayServiceAdapter) CallToolOperation(toolID uint, operationID string, params map[string][]string, payload map[string]interface{}, headers map[string][]string) (interface{}, error) {
	return a.CallToolOperationContext(context.Background(), toolID, operationID, params, payload, headers)
}

// CallToolOperationContext is CallToolOperation bound to ctx: the upstream
// call is cancelled with its caller and carries the caller's trace context.
func (a *GatewayServiceAdapter) CallToolOperationContext(ctx context.Context, toolID uint, operationID string, params map[string][]string, payload map[string]interface{}, headers map[string][]string) (interface{}, error) {
	tool, err := a.GetToolByID(toolID)
	if err != nil {
		return nil, fmt.Errorf("failed to get tool %d: %w", toolID, err)
	}

	if tool.OASSpec == "" {
		return nil, fmt.Errorf("tool %d has no OpenAPI specification", toolID)
	}

	// Decode the base64 OpenAPI spec
	decodedSpec, err := base64.StdEncoding.DecodeString(tool.OASSpec)
	if err != nil {
		return nil, fmt.Errorf("failed to decode tool OpenAPI spec: %w", err)
	}

	// Build client options with auth if configured; the hub's "Allow
	// internal host" switch exempts the tool's own host.
	opts := []universalclient.ClientOption{universalclient.WithAllowInternalHost(tool.AllowInternalHost)}
	if tool.AuthKey != "" {
		schemaName := tool.AuthSchemaName
		if schemaName == "" {
			schemaName = "apiKey"
		}
		opts = append(opts, universalclient.WithAuth(schemaName, tool.AuthKey))
	}

	client, err := universalclient.NewClient(decodedSpec, "", opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create universal client for tool %d: %w", toolID, err)
	}

	result, err := client.CallOperationWithContext(ctx, operationID, params, payload, headers)
	if err != nil {
		return nil, fmt.Errorf("tool operation %s failed: %w", operationID, err)
	}

	return result, nil
}

// GetModelPriceByModelNameAndVendor returns model pricing from database
//
// It runs after every response, so the answer is cached per model and vendor
// until the configuration changes. A model without a price is cached too: the
// model name comes from the response, and an unpriced model would otherwise
// cost a query on every request. Lookup failures are not cached.
func (a *GatewayServiceAdapter) GetModelPriceByModelNameAndVendor(modelName, vendor string) (*models.ModelPrice, error) {
	price, err := a.modelPrices.Load(vendor+"\x00"+modelName, func() (models.ModelPrice, error) {
		return a.loadModelPrice(modelName, vendor)
	})
	if err != nil {
		// Same zero pricing as a missing price, but not cached.
		log.Debug().Err(err).Str("model", modelName).Str("vendor", vendor).Msg("Pricing lookup failed, using zero rates")
		zero := zeroModelPrice(modelName, vendor)
		return &zero, nil
	}
	return &price, nil
}

// FindModelPrice is GetModelPriceByModelNameAndVendor, which stores no price here.
func (a *GatewayServiceAdapter) FindModelPrice(modelName, vendor string) (*models.ModelPrice, error) {
	return a.GetModelPriceByModelNameAndVendor(modelName, vendor)
}

// loadModelPrice reads a price from the database. A missing price is the zero
// price, not an error.
func (a *GatewayServiceAdapter) loadModelPrice(modelName, vendor string) (models.ModelPrice, error) {
	// Look up pricing in database using management service
	dbPrice, err := a.management.GetModelPrice(modelName, vendor)

	if errors.Is(err, gorm.ErrRecordNotFound) {
		// Return zero pricing if not found (matches AI Studio behavior which auto-creates
		// a zero-priced record). Using non-zero defaults would cause phantom costs in
		// dashboards when no price has been explicitly configured.
		log.Debug().Str("model", modelName).Str("vendor", vendor).Msg("No pricing found, using zero rates")
		return zeroModelPrice(modelName, vendor), nil
	}
	if err != nil {
		return models.ModelPrice{}, err
	}

	// Convert database model to midsommar model
	return models.ModelPrice{
		ID:           dbPrice.ID,
		ModelName:    dbPrice.ModelName,
		Vendor:       dbPrice.Vendor,
		CPT:          dbPrice.CPT,
		CPIT:         dbPrice.CPIT,
		CacheWritePT: dbPrice.CacheWritePT,
		CacheReadPT:  dbPrice.CacheReadPT,
		Currency:     dbPrice.Currency,
		// Priced by the proxy's models.ChatRecordCostTTL, as on the hub.
		CacheWrite1hPT: dbPrice.CacheWrite1hPT,
	}, nil
}

func zeroModelPrice(modelName, vendor string) models.ModelPrice {
	return models.ModelPrice{
		ID:        0,
		ModelName: modelName,
		Vendor:    vendor,
		CPT:       0,
		CPIT:      0,
		Currency:  "USD",
	}
}

// GetFilterByID returns a filter by ID
func (a *GatewayServiceAdapter) GetFilterByID(id uint) (*models.Filter, error) {
	dbFilter, err := a.filterService.GetFilter(id)
	if err != nil {
		return nil, err
	}

	return convertDatabaseFilterToModel(a.crypto, dbFilter), nil
}

// convertDatabaseFilterToModel maps an edge filter row onto the shared
// models.Filter the proxy's filter chain runs. Kind and Config are what make
// a guardrail filter a guardrail filter at the edge; an invalid Config is
// logged and left nil, which the runner reports as a misconfigured filter.
// crypto decrypts the guardrail's secret connection values.
func convertDatabaseFilterToModel(crypto CryptoServiceInterface, dbFilter *database.Filter) *models.Filter {
	f := &models.Filter{
		ID:             dbFilter.ID,
		Name:           dbFilter.Name,
		Description:    dbFilter.Description,
		Script:         []byte(dbFilter.Script),
		ResponseFilter: dbFilter.ResponseFilter,
		Namespace:      dbFilter.Namespace,
		Kind:           dbFilter.Kind,
		Mode:           dbFilter.Mode,
	}
	// The hub's timestamps identify the filter version; the runner keys its
	// prepared-config cache on ID and UpdatedAt.
	f.CreatedAt = dbFilter.CreatedAt
	f.UpdatedAt = dbFilter.UpdatedAt
	if f.Kind == "" {
		f.Kind = models.FilterKindScript
	}
	if f.Kind == models.FilterKindGuardrail {
		f.Config = parsedGuardrailConfig(crypto, dbFilter)
	}
	return f
}

// Filters are materialised onto the LLM on every request, so the guardrail
// config JSON the hub sent is parsed once per distinct text and reused from
// a bounded least-recently-used cache; concurrent first requests share one
// parse. The map is read-only downstream (the runner marshals it back out).
// The key is the text's digest, not the filter's version: the hub resolves
// secret references into the text on every snapshot, so a rotated secret
// changes the text without changing the filter's UpdatedAt. The secret
// connection values travel encrypted in the text (connection_encrypted) and
// are decrypted here, as an LLM's API key is where the gateway builds it.
const parsedConfigsMax = 1024

var parsedConfigs = lrucache.New[map[string]any](parsedConfigsMax)

func parsedGuardrailConfig(crypto CryptoServiceInterface, dbFilter *database.Filter) map[string]any {
	key := guardrails.CacheDigest([]byte(dbFilter.Config))
	cfg, err := parsedConfigs.Do(key, func() (map[string]any, error) {
		cfg, err := guardrails.ConfigFromJSON(dbFilter.Config)
		if err != nil || cfg == nil {
			return cfg, err
		}
		decrypt := func(c string) (string, error) {
			if crypto == nil {
				return "", fmt.Errorf("no decrypter")
			}
			return crypto.Decrypt(c)
		}
		if failed := guardrails.DecryptEdgeConnection(cfg, decrypt); len(failed) > 0 {
			log.Error().Uint("filter_id", dbFilter.ID).Strs("fields", failed).
				Msg("Failed to decrypt guardrail connection secrets - the provider gets a refused key")
		}
		return cfg, nil
	})
	if err != nil {
		log.Error().Err(err).Uint("filter_id", dbFilter.ID).Msg("Guardrail filter config from hub is not valid JSON")
		return nil
	}
	return cfg
}

// GetAllFilters returns all filters with pagination
func (a *GatewayServiceAdapter) GetAllFilters(pageSize int, pageNumber int, all bool) ([]models.Filter, int64, int, error) {
	// Calculate limit and offset
	limit := pageSize
	if all {
		limit = 1000 // Large number to get all
	}
	
	dbFilters, total, err := a.filterService.ListFilters(pageNumber, limit, true)
	if err != nil {
		return nil, 0, 0, err
	}

	// Convert database filters to models
	modelFilters := make([]models.Filter, len(dbFilters))
	for i := range dbFilters {
		modelFilters[i] = *convertDatabaseFilterToModel(a.crypto, &dbFilters[i])
	}

	totalPages := 1
	if pageSize > 0 && !all {
		totalPages = int((total + int64(pageSize) - 1) / int64(pageSize))
	}

	return modelFilters, total, totalPages, nil
}

// Conversion helper functions
func (a *GatewayServiceAdapter) convertDatabaseLLMToModel(dbLLM *database.LLM) models.LLM {
	// Decrypt the API key for the AI Gateway to use
	apiKey := ""
	if dbLLM.APIKeyEncrypted != "" {
		decryptedKey, err := a.crypto.Decrypt(dbLLM.APIKeyEncrypted)
		if err != nil {
			log.Error().Err(err).Uint("llm_id", dbLLM.ID).Msg("Failed to decrypt API key")
			apiKey = "" // Don't provide invalid key
		} else {
			apiKey = decryptedKey
		}
	}

	// Convert associated filters
	filters := make([]*models.Filter, len(dbLLM.Filters))
	for i := range dbLLM.Filters {
		filters[i] = convertDatabaseFilterToModel(a.crypto, &dbLLM.Filters[i])
	}

	// Convert allowed models from JSON
	var allowedModels []string
	if len(dbLLM.AllowedModels) > 0 {
		if err := json.Unmarshal(dbLLM.AllowedModels, &allowedModels); err != nil {
			log.Error().Err(err).Uint("llm_id", dbLLM.ID).Msg("Failed to unmarshal allowed models")
			allowedModels = []string{} // Default to empty slice on error
		}
	}

	// Convert metadata from JSON
	var metadata models.JSONMap
	if len(dbLLM.Metadata) > 0 {
		if err := json.Unmarshal(dbLLM.Metadata, &metadata); err != nil {
			log.Error().Err(err).Uint("llm_id", dbLLM.ID).Msg("Failed to unmarshal LLM metadata")
		}
	}
	// Its credentials are stored encrypted apart; decrypt them for the
	// vendor client
	metadata = overlayLLMMetadataSecrets(a.crypto, dbLLM.ID, metadata, dbLLM.MetadataSecretsEncrypted)

	// Convert the failover waterfall from JSON. This is what the shared proxy
	// reads, so once it is set the edge fails over exactly as the hub does.
	var failover models.LLMFailover
	if len(dbLLM.Failover) > 0 {
		if err := json.Unmarshal(dbLLM.Failover, &failover); err != nil {
			log.Error().Err(err).Uint("llm_id", dbLLM.ID).Msg("Failed to unmarshal LLM failover")
			failover = models.LLMFailover{}
		}
	}

	// Per-tier price multiplier overrides: the shared proxy prices edge
	// usage with them exactly as the hub does.
	var priceMultipliers models.LLMPriceMultipliers
	if len(dbLLM.PriceMultipliers) > 0 {
		if err := json.Unmarshal(dbLLM.PriceMultipliers, &priceMultipliers); err != nil {
			log.Error().Err(err).Uint("llm_id", dbLLM.ID).Msg("Failed to unmarshal LLM price multipliers")
			priceMultipliers = nil
		}
	}

	// Selectable models: the shared Anthropic bridge resolves the client's
	// model against them exactly as the hub does.
	var selectableModels []string
	if len(dbLLM.SelectableModels) > 0 {
		if err := json.Unmarshal(dbLLM.SelectableModels, &selectableModels); err != nil {
			log.Error().Err(err).Uint("llm_id", dbLLM.ID).Msg("Failed to unmarshal LLM selectable models")
			selectableModels = nil
		}
	}

	// The native API resource signing keys are held in plaintext in memory,
	// as the API key is (models.LLM.ResourceSigningKeys reads them as is).
	var signingSecret, signingPrev string
	if dbLLM.ResourceSigningSecretEncrypted != "" {
		if v, err := a.crypto.Decrypt(dbLLM.ResourceSigningSecretEncrypted); err != nil {
			log.Error().Err(err).Uint("llm_id", dbLLM.ID).Msg("Failed to decrypt resource signing secret")
		} else {
			signingSecret = v
		}
	}
	if dbLLM.ResourceSigningSecretPrevEncrypted != "" {
		if v, err := a.crypto.Decrypt(dbLLM.ResourceSigningSecretPrevEncrypted); err != nil {
			log.Error().Err(err).Uint("llm_id", dbLLM.ID).Msg("Failed to decrypt previous resource signing secret")
		} else {
			signingPrev = v
		}
	}

	llm := models.LLM{
		Model:         gorm.Model{ID: dbLLM.ID, CreatedAt: dbLLM.CreatedAt, UpdatedAt: dbLLM.UpdatedAt},
		ID:            dbLLM.ID,
		Name:          dbLLM.Slug, // Use slug as name for AI Gateway routing
		Vendor:        models.Vendor(dbLLM.Vendor),
		APIKey:        apiKey,
		APIEndpoint:   dbLLM.Endpoint,
		DefaultModel:  dbLLM.DefaultModel,
		Active:        dbLLM.IsActive,
		MonthlyBudget: &dbLLM.MonthlyBudget,
		BudgetPeriod:  dbLLM.BudgetPeriod,
		BudgetStartDate: dbLLM.BudgetStartDate,
		Filters:       filters,
		AllowedModels: allowedModels,
		DontLogBodies: dbLLM.DontLogBodies,
		Metadata:      metadata,
		Failover:      failover,

		ResourceSigningSecret:        signingSecret,
		ResourceSigningSecretPrev:    signingPrev,
		ResourceSigningPrevExpiresAt: dbLLM.ResourceSigningPrevExpiresAt,
		VendorWorkspaceID:            dbLLM.VendorWorkspaceID,
		PriceMultipliers:             priceMultipliers,
		SelectableModels:             selectableModels,
		TracingContentModeMax:        dbLLM.TracingContentModeMax,
		TracingPropagationOptOut:     dbLLM.TracingPropagationOptOut,
		VendorEndUserID:              dbLLM.VendorEndUserID,
		AllowInternalHost:            dbLLM.AllowInternalHost,
		IdentityRequirements:         identityRequirementsModel(dbLLM.IdentityRequirements),
	}

	log.Debug().
		Uint("llm_id", llm.ID).
		Str("name", llm.Name).
		Str("db_slug", dbLLM.Slug).
		Str("db_name", dbLLM.Name).
		Str("vendor", string(llm.Vendor)).
		Str("endpoint", llm.APIEndpoint).
		Bool("active", llm.Active).
		Msg("Converted database LLM to models.LLM")

	return llm
}

func (a *GatewayServiceAdapter) convertDatabaseCredentialToModel(dbCred *database.Credential) models.Credential {
	return models.Credential{
		Model:  gorm.Model{ID: dbCred.ID, CreatedAt: dbCred.CreatedAt, UpdatedAt: dbCred.UpdatedAt},
		ID:     dbCred.ID,
		KeyID:  dbCred.KeyID,
		Secret: dbCred.SecretHash, // Note: this is the hashed version
		Active: dbCred.IsActive,
	}
}

func (a *GatewayServiceAdapter) convertDatabaseAppToModel(dbApp *database.App) models.App {
	// Convert LLM associations to models.LLM slice
	llms := make([]models.LLM, len(dbApp.LLMs))
	for i, dbLLM := range dbApp.LLMs {
		llms[i] = a.convertDatabaseLLMToModel(&dbLLM)
	}
	
	log.Debug().
		Uint("app_id", dbApp.ID).
		Str("app_name", dbApp.Name).
		Uint("user_id", dbApp.UserID).
		Int("llm_count", len(llms)).
		Msg("Converting database app to model with UserID for analytics")

	// Log each LLM for debugging
	for _, llm := range llms {
		log.Debug().
			Uint("app_id", dbApp.ID).
			Uint("llm_id", llm.ID).
			Str("llm_name", llm.Name).
			Msg("App has access to LLM")
	}

	// Convert Tool associations to models.Tool slice
	tools := make([]models.Tool, len(dbApp.Tools))
	for i, dbTool := range dbApp.Tools {
		tools[i] = a.convertDatabaseToolToModel(&dbTool)
	}

	// Convert Datasource associations to models.Datasource slice
	datasources := make([]models.Datasource, len(dbApp.Datasources))
	for i, dbDS := range dbApp.Datasources {
		datasources[i] = a.convertDatabaseDatasourceToModel(&dbDS)
	}

	// Router grants: the gateway checks them by id and lists them by slug.
	modelRouters := make([]models.ModelRouter, len(dbApp.ModelRouters))
	for i, r := range dbApp.ModelRouters {
		modelRouters[i] = models.ModelRouter{ID: r.ID, Name: r.Name, Slug: r.Slug, Namespace: r.Namespace, Active: r.IsActive}
	}
	semanticRouters := make([]models.SemanticRouter, len(dbApp.SemanticRouters))
	for i, r := range dbApp.SemanticRouters {
		semanticRouters[i] = models.SemanticRouter{ID: r.ID, Name: r.Name, Slug: r.Slug, Namespace: r.Namespace, Active: r.IsActive}
	}

	// Agent tracing overrides; the hub never sends owner_may_view_content.
	var tracing models.AppTracingSettings
	if len(dbApp.Tracing) > 0 {
		if err := json.Unmarshal(dbApp.Tracing, &tracing); err != nil {
			log.Error().Err(err).Uint("app_id", dbApp.ID).Msg("Failed to unmarshal app tracing settings")
			tracing = models.AppTracingSettings{}
		}
	}

	modelApp := models.App{
		Model:           gorm.Model{ID: dbApp.ID, CreatedAt: dbApp.CreatedAt, UpdatedAt: dbApp.UpdatedAt},
		ID:              dbApp.ID,
		Name:            dbApp.Name,
		Description:     dbApp.Description,
		UserID:          dbApp.UserID, // Owner user ID (synced from control plane for analytics)
		CredentialID:    dbApp.ID, // Use app ID as credential reference
		IsActive:        dbApp.IsActive, // live switch synced from the hub; the shared proxy refuses inactive apps
		MonthlyBudget:   &dbApp.MonthlyBudget,
		BudgetStartDate: dbApp.BudgetStartDate,
		BudgetPeriod:    dbApp.BudgetPeriod,
		LLMs:            llms,        // Include LLM associations for access control
		Tools:           tools,       // Include Tool associations for access control
		Datasources:     datasources, // Include Datasource associations for access control
		ModelRouters:    modelRouters, // Router grants (Enterprise)
		SemanticRouters: semanticRouters,
		Tracing:         tracing.EdgeSettings(),
	}
	if dbApp.ProjectID != 0 {
		// The project it is charged to (TAS-78/79): require_project and
		// X-Tyk-Project read it.
		pid := dbApp.ProjectID
		modelApp.ProjectID = &pid
	}
	// A member App: a sign-in token's project binding is checked against
	// it (models.SignInAppRefusal, znqr.171).
	modelApp.ManagedByProject = dbApp.ManagedByProject
	modelApp.Kind = KeyApp(dbApp).Kind

	log.Debug().
		Uint("app_id", modelApp.ID).
		Uint("user_id", modelApp.UserID).
		Int("llm_count", len(llms)).
		Int("tool_count", len(tools)).
		Int("ds_count", len(datasources)).
		Msg("Created models.App with UserID for analytics tracking")

	return modelApp
}

// KeyApp is dbApp with what the identity of its own key needs
// (proxy.AppKeyIdentity). Only the kind project_member is passed on: whether
// an App is an agent is the agent registry's to say.
func KeyApp(dbApp *database.App) *models.App {
	app := &models.App{ID: dbApp.ID, UserID: dbApp.UserID}
	if dbApp.MemberKey() {
		app.Kind = models.AppKindProjectMember
	}
	return app
}

// convertDatabaseToolToModel converts a database Tool to a models.Tool
func (a *GatewayServiceAdapter) convertDatabaseToolToModel(dbTool *database.Tool) models.Tool {
	// Decrypt auth key
	authKey := ""
	if dbTool.AuthKeyEncrypted != "" {
		decryptedKey, err := a.crypto.Decrypt(dbTool.AuthKeyEncrypted)
		if err != nil {
			log.Error().Err(err).Uint("tool_id", dbTool.ID).Msg("Failed to decrypt tool auth key")
		} else {
			authKey = decryptedKey
		}
	}

	// Convert associated filters
	var filters []models.Filter
	for i := range dbTool.Filters {
		filters = append(filters, *convertDatabaseFilterToModel(a.crypto, &dbTool.Filters[i]))
	}

	return models.Tool{
		// Timestamps matter: the gateway's MCP server and parsed-spec caches
		// are keyed on the tool's version, and a zero UpdatedAt makes every
		// comparison match, so the caches would never invalidate on an edge.
		Model:               gorm.Model{ID: dbTool.ID, CreatedAt: dbTool.CreatedAt, UpdatedAt: dbTool.UpdatedAt},
		ID:                  dbTool.ID,
		Name:                dbTool.Name,
		Slug:                dbTool.Slug,
		Description:         dbTool.Description,
		ToolType:            dbTool.ToolType,
		OASSpec:             dbTool.OASSpec,
		AvailableOperations: dbTool.AvailableOperations,
		PrivacyScore:        dbTool.PrivacyScore,
		AuthKey:             authKey,
		AuthSchemaName:      dbTool.AuthSchemaName,
		Active:              dbTool.Active,
		RESTAccessDisabled:  dbTool.RESTAccessDisabled,
		MCPAccessDisabled:   dbTool.MCPAccessDisabled,
		Namespace:           dbTool.Namespace,
		Filters:             filters,
		TracingContentModeMax: dbTool.TracingContentModeMax,
		AllowInternalHost:     dbTool.AllowInternalHost,
	}
}

// convertDatabaseDatasourceToModel converts a database Datasource to a models.Datasource
func (a *GatewayServiceAdapter) convertDatabaseDatasourceToModel(dbDS *database.Datasource) models.Datasource {
	// Decrypt connection strings and API keys
	connString := ""
	if dbDS.DBConnStringEncrypted != "" {
		if decrypted, err := a.crypto.Decrypt(dbDS.DBConnStringEncrypted); err == nil {
			connString = decrypted
		} else {
			log.Error().Err(err).Uint("ds_id", dbDS.ID).Msg("Failed to decrypt datasource connection string")
		}
	}

	connAPIKey := ""
	if dbDS.DBConnAPIKeyEncrypted != "" {
		if decrypted, err := a.crypto.Decrypt(dbDS.DBConnAPIKeyEncrypted); err == nil {
			connAPIKey = decrypted
		} else {
			log.Error().Err(err).Uint("ds_id", dbDS.ID).Msg("Failed to decrypt datasource API key")
		}
	}

	embedAPIKey := ""
	if dbDS.EmbedAPIKeyEncrypted != "" {
		if decrypted, err := a.crypto.Decrypt(dbDS.EmbedAPIKeyEncrypted); err == nil {
			embedAPIKey = decrypted
		} else {
			log.Error().Err(err).Uint("ds_id", dbDS.ID).Msg("Failed to decrypt embedder API key")
		}
	}

	// The hub sends the datasource's embedder flattened into the embed_*
	// fields; rebuild it as a standalone embedder in memory. A hub from before
	// Embedders sent Vertex's project:location and key only in the vector
	// store fields, which the Vertex embedder used to read.
	var embedder *models.Embedder
	if dbDS.EmbedVendor != "" {
		embedder = &models.Embedder{
			Vendor:    models.Vendor(dbDS.EmbedVendor),
			Endpoint:  dbDS.EmbedUrl,
			APIKey:    embedAPIKey,
			ModelName: dbDS.EmbedModel,
			// The hub sends the effective switch (a linked embedder's is its
			// LLM's); the edge's embedder is standalone.
			AllowInternalHost: dbDS.EmbedAllowInternalHost,
		}
		if embedder.Vendor == models.VERTEX && embedder.Endpoint == "" {
			embedder.Endpoint = connString
			if embedder.APIKey == "" {
				embedder.APIKey = connAPIKey
			}
		}
	}

	ds := models.Datasource{
		Model:            gorm.Model{ID: dbDS.ID, CreatedAt: dbDS.CreatedAt, UpdatedAt: dbDS.UpdatedAt},
		ID:               dbDS.ID,
		Name:             dbDS.Name,
		ShortDescription: dbDS.ShortDescription,
		LongDescription:  dbDS.LongDescription,
		Icon:             dbDS.Icon,
		Url:              dbDS.Url,
		PrivacyScore:     dbDS.PrivacyScore,
		DBSourceType:     dbDS.DBSourceType,
		DBConnString:     connString,
		DBConnAPIKey:     connAPIKey,
		DBName:           dbDS.DBName,
		Active:           dbDS.Active,
		Namespace:        dbDS.Namespace,
		TracingContentModeMax: dbDS.TracingContentModeMax,
		AllowInternalHost:     dbDS.AllowInternalHost,
		IdentityRequirements:  identityRequirementsModel(dbDS.IdentityRequirements),
	}
	ds.Embedder = embedder
	return ds
}
// identityRequirementsModel is an edge LLM's or datasource's identity
// requirements as the proxy reads them (TAS-123).
func identityRequirementsModel(r database.IdentityRequirements) models.IdentityRequirements {
	return models.IdentityRequirements{
		MinAssurance:       r.MinAssurance,
		RequireSubject:     r.RequireSubject,
		MaxDelegationDepth: r.MaxDelegationDepth,
		RequiredACR:        r.RequiredACR,
	}
}

// SetUserEntitlements has the adapter answer the gateway's entitlement
// lookups (services.UserEntitlementsSource, TAS-84 znqr.25) from the token
// user links the control plane sent.
func (a *GatewayServiceAdapter) SetUserEntitlements(store *TokenBindingStore) {
	a.userEntitlements = store
}

// errNoUserEntitlements: no token user links store is attached, so the
// gateway answers 503 rather than refusing the user as not entitled.
var errNoUserEntitlements = errors.New("no token user links store is attached")

// UserEntitlements returns the entitlements of a user this edge holds a
// link of; nil (refused) for one it holds none of. With no store it fails.
func (a *GatewayServiceAdapter) UserEntitlements(_ context.Context, userID uint) (*delegation.Entitlements, error) {
	if a.userEntitlements == nil {
		return nil, errNoUserEntitlements
	}
	e, ok := a.userEntitlements.EntitlementsOf(userID)
	if !ok {
		return nil, nil
	}
	return e, nil
}
