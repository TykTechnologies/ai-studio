package models

import (
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/gosimple/slug"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func InitModels(db *gorm.DB) error {
	// Migration: model_mappings moved from pool_id to vendor_id
	// Drop the old pool_id column if it exists (this is a breaking schema change)
	if db.Migrator().HasColumn(&ModelMapping{}, "pool_id") {
		// First, clear any existing mappings that reference pool_id
		// (they're orphaned now since we changed to vendor_id)
		db.Exec("DELETE FROM model_mappings WHERE vendor_id IS NULL OR vendor_id = 0")
		// Then drop the old column
		if err := db.Migrator().DropColumn(&ModelMapping{}, "pool_id"); err != nil {
			// Log but don't fail - column might already be dropped
			// or this might be a fresh install
		}
	}

	// Migration: Drop orphaned slug column from plugins table
	// The slug field was removed from the Plugin model but the column remained
	// in the database with a NOT NULL constraint, causing INSERT failures.
	if db.Migrator().HasColumn(&Plugin{}, "slug") {
		if err := db.Migrator().DropColumn(&Plugin{}, "slug"); err != nil {
			// Log but don't fail - column might already be dropped
		}
	}

	// The llm_filters join carries the chain order; registering the join
	// model makes AutoMigrate add order_index to existing installs.
	if err := RegisterJoinModels(db); err != nil {
		return err
	}

	// App identity bindings: drop the indexes of one binding per App
	// before AutoMigrate creates the new ones (app_binding.go).
	if err := prepareAppBindingIndexes(db); err != nil {
		return err
	}
	if err := prepareIntegrityIndexes(db, &ToolDefinitionPin{}, &InstructionFileVersion{}); err != nil {
		return err
	}

	if err := db.AutoMigrate(
		&User{},      //Done
		&Group{},     //Done
		&LLM{},       //Done
		&Catalogue{}, //Done
		&Tag{},
		&Datasource{},    //Done
		&DataCatalogue{}, //Done
		&Credential{},    // Done [partially handled by Apps]
		&App{},           // Done
		&LLMSettings{},   //Done
		&Chat{},
		&CMessage{},
		&Tool{},       //Done
		&ModelPrice{}, //Done
		&Filter{},     // Done
		&ChatHistoryRecord{},
		&ToolCatalogue{}, // Done
		&secrets.Secret{},
		&LLMChatRecord{},
		&Notification{},   // For storing notifications
		&SecretReference{}, // Which LLMs/tools/datasources read which secret
		&PromptTemplate{}, // For storing prompt templates
		&OAuthClient{},
		&AuthCode{},
		&AccessToken{},
		&RefreshToken{}, // Rotating MCP OAuth refresh tokens (hash only)
		&PendingOAuthRequest{},
		&OAuthClientAssertionJTI{},
		&DeviceAuthorization{},   // RFC 8628 device grant (hashes only)
		&AgentPolicyAssignment{}, // Policy packs of sign-in agent types (znqr.32)
		// Coding-agent governance (TAS-83)
		&CatalogAgentType{},  // Agent type catalog
		&WorkUnit{},          // Agent sessions and turns
		&Dimension{},         // Open key/value attribution of records
		&PolicyPack{},        // Managed policies
		&PolicyPackVersion{}, // Their published versions (immutable)
		&PolicyClient{},      // Which version each sign-in was served
		// Hub-and-Spoke Models
		&EdgeInstance{},       // Edge instance tracking
		&EdgeToken{},          // Namespace-bound edge credentials (hash only)
		&ClusterNode{},        // Running Studio replicas (pkg/cluster)
		&ClusterEvent{},       // Cluster event log (pkg/cluster)
		&ClusterLease{},       // Leader lease for singleton jobs (pkg/cluster)
		&ClusterCounter{},     // Counters shared by every replica (budget sync sequence)
		&DataKeySalt{},        // The database's salt for data-key encryption (App credentials)
		&StudioSchema{},       // Schema version (see schema_version.go)
		&PushOperation{},      // Configuration pushes (services/pushes)
		&EdgePushCommand{},    // One per push and target edge
		&Plugin{},             // Plugin configurations
		&LLMPlugin{},          // LLM-Plugin associations
		&EndpointAuthPlugin{}, // Auth plugins on datasources, tools, routers and plugin endpoints
		&PluginConfigSchema{}, // Plugin config schema cache
		&RegisteredPlugin{},   // Registered plugins with parsed manifests
		&UIRegistry{},         // UI component registry
		&PluginData{},         // Plugin key-value storage
		&AgentConfig{},        // Agent plugin configurations
		// Marketplace Models
		&MarketplacePlugin{},      // Marketplace plugin catalog cache
		&MarketplaceIndex{},       // Marketplace index metadata
		&InstalledPluginVersion{}, // Installed plugin version tracking
		&MarketplaceConfig{},      // Marketplace configuration
		&BrandingSettings{},       // UI branding customization
		&BrandingAsset{}, // Uploaded logo and favicon (bytes in the database)
		// Sync Status Models
		&NamespaceSyncStatus{}, // Namespace configuration sync status tracking
		&SyncAuditLog{},        // Sync audit log for control-edge synchronization
		&AuditRecord{},         // Platform audit trail (Enterprise; table exists in CE, unused)
		// RBAC Models (Enterprise; tables exist in CE, unused)
		&Role{},        // Named permission bundles
		&RoleBinding{}, // Role assignments to users and groups
		// Model Router Models (Enterprise)
		&ModelRouter{},  // Model router configurations
		&ModelPool{},    // Model pools with patterns
		&PoolVendor{},   // Pool-LLM vendor associations
		&ModelMapping{}, // Model name mappings
		// Semantic Router Models (Enterprise)
		&SemanticRouter{},       // Semantic router configurations
		&SemanticRouterTarget{}, // What each semantic router may send text to
		// Embedders: reusable embedding configurations
		&Embedder{},
		// Scheduler Models
		&PluginSchedule{},          // Plugin scheduled tasks
		&PluginScheduleExecution{}, // Schedule execution history
		&SchedulerLease{},          // Scheduler leader election
		// Export Models
		&ProxyLogExport{}, // Proxy log export jobs (Enterprise)
		// UGC (User-Generated Content) Models
		&Submission{},          // Community resource submissions
		&AttestationTemplate{}, // Admin-configurable attestation templates
		&SubmissionVersion{},   // Resource version snapshots for rollback
		&SubmissionActivity{},  // Submission review action audit trail
		// Pluggable Resource Types
		&PluginResourceType{},  // Plugin-registered resource types
		&PluginPermissionResource{}, // Plugin-declared RBAC resources
		&AppPluginResource{},   // App ↔ plugin resource instance associations
		&GroupPluginResource{}, // Group ↔ plugin resource instance access control
		// Governed Metadata Models (Enterprise)
		&MetadataSchema{},      // Admin/plugin-defined governed metadata schemas
		&MetadataVocabulary{},  // Controlled vocabularies for schema fields
		&ObjectMetadata{},      // Governed metadata values per object
		&ObjectMetadataAudit{}, // Governed metadata change audit trail
		// Webhook Models (Enterprise; tables exist in CE, unused)
		&WebhookTarget{},          // Approved outbound endpoints
		&WebhookEvent{},           // Persisted bus events (fan-out source, replay)
		&WebhookDelivery{},        // Per (event, target) outbox rows
		&WebhookDeliveryAttempt{}, // Per-attempt delivery log
		// Tyk Dashboard MCP integration (Enterprise; tables exist in CE, unused)
		&TykConnection{},       // Dashboard connections (credentials encrypted)
		&MCPServer{},           // MCP proxies catalogued from a Dashboard
		&TykPolicy{},           // Cached Tyk security policies
		&MCPServerPolicyPin{},  // Policy bundles pinned to MCP servers
		&MCPSyncRun{},          // Discovery sync run log
		&MCPAccessGrant{},      // Who has access to which MCP server
		&MCPCredential{},       // Tyk keys minted for Apps (ledger; plaintext never stored)
		&MCPAggregator{},       // Tyk MCP aggregator proxies, one per App and connection (opt-in)
		&TykGatewayNode{},       // Nodes of Tyk OSS Gateway connections
		&TykGatewayDefinition{}, // Desired MCP proxies Studio owns on Tyk OSS Gateways (encrypted)
		&TykConnectionIngest{},  // Analytics ingest tokens (hash only) and state per connection
		&TykIngestStat{},        // Hourly analytics ingest counters per connection
		// Team budgets (Enterprise; tables exist in CE for team cost reporting)
		&TeamBudget{},         // Per-team budget, allocation pool and enforcement
		&TeamBudgetSettings{}, // Global team budget switch
		// Budgets per signed-in user and per agent type (Enterprise, TAS-121)
		&IdentityBudget{},
		// License limits and App quotas (services/entitlements; Enterprise,
		// tables exist in CE, unused)
		&LicensedNamespace{},   // Namespaces holding a licensed slot
		&NamespaceWait{},       // Namespaces waiting for a licensed slot
		&TeamAppQuota{},        // Per-team, per-member self-service App quota
		&QuotaLock{},           // Rows locked while a limit is counted
		&UserNoticeDismissal{}, // Near-limit notices a user dismissed
		// Native API extensions (pkg/nativeapi)
		&NativeResource{}, // Vendor resources created on this node (message batches)
		// Trusted prompt templates (features/TrustedPromptTemplates.md)
		&AppPromptTemplate{},
		// Guardrail exceptions (features/GuardrailExceptions.md)
		&GuardrailException{},
		// Built-in rate limiting (features/RateLimiting.md)
		&LLMRateLimitRule{},
		&RateLimitSettings{},
		// Token authentication on Microgateways (TAS-51)
		&TokenIssuer{},
		&TokenAuthSettings{},
		&TokenAuthTemplateMapping{},
		// SPIFFE trust domains (contract R10)
		&SPIFFETrustDomain{},
		&AppTokenBinding{},
		&EndpointTokenAuth{},
		// Users of verified token subjects (contract R12)
		&UserExternalIdentity{},
		&UserTokenGroups{},
		// Workspaces: the owner of every stamped object (workspace.go)
		&Workspace{},
		// Spend anomaly detection (TAS-64, spend_anomaly.go)
		&SpendRollupHour{},
		&SpendAnomalyExclusion{},
		&SpendAnomalyState{},
		&SpendAnomaly{},
		&SpendAnomalyOutbox{},
		&SpendAnomalyMute{},
		&SpendAnomalySettings{},
		// LLM performance analytics (TAS-135, performance_rollup.go)
		&PerformanceRollupHour{},
		&PerformanceRouterHour{},
		&PerformanceRollupState{},
		// What coding agents cost per user and day (TAS-116, agent_spend.go)
		&AgentSpendDay{},
		&AgentSpendState{},
		// Retention of chat records, proxy logs and compliance events
		// (TAS-108, retention.go)
		&RetentionSetting{},
		&RetentionRun{},
		&RetentionStatus{},
		&UsageDaily{},
		&UsageDailyState{},
		// Projects (Enterprise; tables exist in CE, unused; project.go)
		&Project{},
		&ProjectAsset{},
		&ProjectMember{},
		&ProjectInvite{},
		&ProjectRole{},
		&ProjectSettings{},
		// Coding-agent governance controls (TAS-98; Enterprise except the
		// repositories, tables exist in CE)
		&ToolDecisionSettings{},
		&PolicySigningKey{},
		&AgentPolicyGroupAssignment{},
		&PolicyRollout{},
		&ToolDefinitionPin{},
		&InstructionFileVersion{},
		&IntegrityAlert{},
		&IntegrityAlertSession{},
		&IntegrityAlertLimit{},
		&IntegrityToolWatch{},
		&VendorConnector{},
		&VendorUsageDay{},
		&VendorIdentity{},
		&VendorSeatPrice{},
		&BypassFinding{},
		&VCSRepository{},
		&WorkUnitRepository{},
		&VCSReport{},
		&RepositoryUsageDaily{},
		&BudgetBehaviour{},
		&SessionCap{},
		&BudgetLogOnlyHit{},
		&GovernanceOutbox{},
	); err != nil {
		return err
	}
	if err := migrateToolDecisions(db); err != nil {
		return err
	}

	// The context ledger (Enterprise; tables exist in CE, unused; ledger.go).
	if err := migrateLedger(db); err != nil {
		return err
	}

	// external_id: the partial unique index on every table embedding
	// ExternalRef (external_ref.go). Runs on every start (IF NOT EXISTS).
	if err := EnsureExternalIDIndexes(db); err != nil {
		return err
	}
	if err := ensureSpendAnomalyExternalIDIndexes(db); err != nil {
		return err
	}
	if err := ensureProjectIndexes(db); err != nil {
		return err
	}
	if err := ensureAppBindingIndexes(db); err != nil {
		return err
	}
	// Sign-in clients (znqr.32): self_registered replaces "no owner". Runs
	// on every start, so a start interrupted after the column was added
	// still marks the clients written before it (fail closed).
	if err := BackfillSelfRegistered(db); err != nil {
		return err
	}
	if err := ensureSignInIndexes(db); err != nil {
		return err
	}
	if err := EnsureAgentTypes(db); err != nil {
		return err
	}
	// Sign-in clients and the context ledger are Enterprise: Community
	// Edition seeds none.
	if config.IsEnterprise() {
		if err := EnsureSignInClients(db); err != nil {
			return err
		}
		if err := EnsureStarterTaxonomy(db); err != nil {
			return err
		}
	}

	// Migration: member Apps written before App kinds are project_member
	// (runs every start; touches only rows an older build wrote).
	if err := BackfillAppKinds(db); err != nil {
		return err
	}

	// Migration: attribute Apps and spend recorded before team budgets
	// existed to their team (runs once).
	if err := BackfillTeamAttribution(db); err != nil {
		return err
	}

	// Workspaces: the Default workspace exists, and every row an older build
	// wrote (workspace_id 0) belongs to it. Runs on every start.
	if _, err := EnsureDefaultWorkspace(db); err != nil {
		return err
	}
	if err := BackfillWorkspaceIDs(db); err != nil {
		return err
	}

	// Migration: price deletes are permanent now; remove the rows earlier
	// versions soft-deleted, which block re-creating those prices.
	if err := PurgeSoftDeletedModelPrices(db); err != nil {
		return err
	}

	// Migration: budgets of 0 meant "no limit"; now nil does (runs once).
	if err := ClearLegacyZeroBudgets(db); err != nil {
		return err
	}

	// Migration: classify users created before auth_source existed.
	if err := BackfillAuthSource(db); err != nil {
		return err
	}

	// Migration: one namespace_sync_status row per logical namespace
	// (legacy "" / "global" rows fold into "default").
	if err := MergeLegacyNamespaceSyncStatus(db); err != nil {
		return err
	}

	// Migration: move datasource embedding settings onto Embedder rows
	// (runs until no datasource carries inline settings).
	if err := MigrateEmbedders(db); err != nil {
		return err
	}

	// Migration: response guardrails stored without a fail mode keep
	// failing open now that an empty one means closed (runs every start;
	// touches only rows without one).
	if err := BackfillResponseGuardrailFailMode(db); err != nil {
		return err
	}

	// Migration: OAuth access tokens and authorization codes are stored as
	// SHA-256 hashes (until the recorded schema version includes hashing).
	if err := HashOAuthSecretsAtRest(db); err != nil {
		return err
	}

	// Migration: token issuers stored without an audience keep accepting
	// any audience now that one is required (runs every start; touches only
	// rows with neither an audience nor the waiver).
	if err := BackfillTokenIssuerAudienceWaiver(db); err != nil {
		return err
	}

	// Derived data: rebuild the secret reference index from the object
	// tables (first boot populates it, later boots repair any drift).
	if err := BackfillSecretReferences(db); err != nil {
		return err
	}

	// Migration: Populate Tool.Slug for existing records
	// This ensures tools created before the Slug field was added get their slugs computed
	var toolCount int64
	db.Model(&Tool{}).Where("slug = '' OR slug IS NULL").Count(&toolCount)
	if toolCount > 0 {
		var tools []Tool
		db.Find(&tools)
		for i := range tools {
			if tools[i].Slug == "" {
				tools[i].Slug = slug.Make(tools[i].Name)
				db.Model(&tools[i]).Update("slug", tools[i].Slug)
			}
		}
	}

	if err := db.Table("group_catalogues").AutoMigrate(&struct {
		GroupID     uint `gorm:"primaryKey"`
		CatalogueID uint `gorm:"primaryKey"`
	}{}); err != nil {
		return err
	}

	// Initialize user-group relationship table
	err := db.Table("user_groups").AutoMigrate(&struct {
		UserID  uint `gorm:"primaryKey"`
		GroupID uint `gorm:"primaryKey"`
	}{})

	return err
}
