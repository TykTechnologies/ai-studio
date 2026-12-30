package api

import (
	"time"

	"github.com/TykTechnologies/midsommar/v2/auth"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
)

// UserInput represents the input for user-related operations
// @Description User input model
type UserInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Email                string `json:"email"`
			Name                 string `json:"name"`
			Password             string `json:"password,omitempty"`
			IsAdmin              *bool  `json:"is_admin"` // omitted means unchanged; roles are the source of truth in Enterprise
			ShowChat             bool   `json:"show_chat"`
			ShowPortal           bool   `json:"show_portal"`
			EmailVerified        bool   `json:"email_verified"`
			NotificationsEnabled bool   `json:"notifications_enabled"`
			AccessToSSOConfig    bool   `json:"access_to_sso_config"`
			Groups               []uint `json:"groups"`
		} `json:"attributes"`
	} `json:"data"`
}

// GroupInput represents the input for group-related operations
// @Description Group input model
type GroupInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Name           string `json:"name"`
			Members        []uint `json:"members"`
			Catalogues     []uint `json:"catalogues"`
			DataCatalogues []uint `json:"data_catalogues"`
			ToolCatalogues []uint `json:"tool_catalogues"`
		} `json:"attributes"`
	} `json:"data"`
}

// GroupDataCatalogueInput represents the input for adding a data catalogue to a group
// @Description Group-DataCatalogue relationship input model
type GroupDataCatalogueInput struct {
	Data struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"data"`
}

// UserGroupInput represents the input for adding a user to a group
// @Description User-group relationship input model
type UserGroupInput struct {
	Data struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"data"`
}

// UserResponse represents the response for user-related operations
// @Description User response model
type UserResponse struct {
	Type       string         `json:"type"`
	ID         string         `json:"id"`
	Attributes UserAttributes `json:"attributes"`
}

// UserAttributes is the user payload. api_key is only present when the
// caller may see it (their own key, or they hold users:write); otherwise
// api_key_hint carries the last four characters.
// @Description User attributes
type UserAttributes struct {
	Email                string             `json:"email"`
	Name                 string             `json:"name"`
	IsAdmin              bool               `json:"is_admin"`
	ShowChat             bool               `json:"show_chat"`
	ShowPortal           bool               `json:"show_portal"`
	EmailVerified        bool               `json:"email_verified"`
	APIKey               string             `json:"api_key,omitempty"`
	APIKeyHint           string             `json:"api_key_hint,omitempty"`
	HasAPIKey            bool               `json:"has_api_key"`
	NotificationsEnabled bool               `json:"notifications_enabled"`
	AccessToSSOConfig    bool               `json:"access_to_sso_config"`
	Role                 string             `json:"role"`

	// AccountType is "" for a person or "service" for a service account.
	AccountType string `json:"account_type"`

	Groups               []GroupResponse    `json:"groups,omitempty"`
	Roles                []rbac.RoleSummary `json:"roles,omitempty"`

	// Provenance and activity. auth_source is local | admin | sso | host;
	// sso_profile_id names the identity provider profile that provisioned
	// (or last signed in) the user.
	AuthSource       string     `json:"auth_source"`
	SSOProfileID     string     `json:"sso_profile_id,omitempty"`
	LastLoginAt      *time.Time `json:"last_login_at,omitempty"`
	LastLoginMethod  string     `json:"last_login_method,omitempty"`
	APIKeyLastUsedAt *time.Time `json:"api_key_last_used_at,omitempty"`

	// Account switch. A disabled user cannot authenticate by any means.
	Disabled   bool       `json:"disabled"`
	DisabledAt *time.Time `json:"disabled_at,omitempty"`

	// BudgetTeamID is the team the user's new Apps and chat spend are
	// attributed to (Enterprise team budgets); null = resolved automatically.
	BudgetTeamID *uint `json:"budget_team_id"`
}

// GroupResponse represents the response for group-related operations
// @Description Group response model
type GroupResponse struct {
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	Attributes GroupAttributes `json:"attributes"`
}

// GroupAttributes is the group (team) payload.
// @Description Group attributes
type GroupAttributes struct {
	Name           string                  `json:"name"`
	Users          []UserResponse          `json:"users,omitempty"`
	Catalogues     []CatalogueResponse     `json:"catalogues,omitempty"`
	DataCatalogues []DataCatalogueResponse `json:"data_catalogues,omitempty"`
	ToolCatalogues []ToolCatalogueResponse `json:"tool_catalogues,omitempty"`
	Roles          []rbac.RoleSummary      `json:"roles,omitempty"`
	// OwnerIDs are the team's owners (members), set on create and update.
	OwnerIDs []uint `json:"owner_ids"`

	ExternalRefAttributes
}

// ErrorResponse represents an error response
// @Description Error response model
type ErrorResponse struct {
	Errors []struct {
		Title  string `json:"title"`
		Detail string `json:"detail"`
	} `json:"errors"`
}

// FieldError is an ErrorResponse error about one field: Source.Pointer is a
// JSON pointer into the request body, so that forms can highlight it.
type FieldError struct {
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Source struct {
		Pointer string `json:"pointer"`
	} `json:"source"`
}

// FieldErrorResponse is an ErrorResponse whose errors are about a field.
type FieldErrorResponse struct {
	Errors []FieldError `json:"errors"`
}

// MetadataValidationError is one governed-metadata validation problem.
// Source.Pointer is a JSON pointer into the request body
// (e.g. /data/attributes/governed_metadata/risk_tier) so forms can highlight the field.
type MetadataValidationError struct {
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Code   string `json:"code,omitempty"`
	Source *struct {
		Pointer string `json:"pointer"`
	} `json:"source,omitempty"`
}

// MetadataValidationErrorResponse is returned with HTTP 422 when governed metadata
// fails validation under an enforcing schema, or when a plugin hook rejects the change.
type MetadataValidationErrorResponse struct {
	Errors []MetadataValidationError `json:"errors"`
}

// LLMInput represents the input for LLM-related operations
// @Description LLM input model
type LLMInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Name             string                 `json:"name"`
			APIKey           string                 `json:"api_key"`
			APIEndpoint      string                 `json:"api_endpoint"`
			PrivacyScore     int                    `json:"privacy_score"`
			ShortDescription string                 `json:"short_description"`
			LongDescription  string                 `json:"long_description"`
			LogoURL          string                 `json:"logo_url"`
			Vendor           string                 `json:"vendor"`
			Active           bool                   `json:"active"`
			Filters          []uint                 `json:"filters"`
			DefaultModel     string                 `json:"default_model"`
			AllowedModels    []string               `json:"allowed_models"`
			// SelectableModels (Bedrock only) are the model ids a client may
			// pick on the Anthropic Messages bridge; each must pass
			// allowed_models. On PATCH an absent key keeps the stored value
			// and null or [] clears it.
			SelectableModels []string               `json:"selectable_models"`
			MonthlyBudget    *float64               `json:"monthly_budget"`
			BudgetStartDate  *string                `json:"budget_start_date"`
			BudgetPeriod     string                 `json:"budget_period"` // "monthly", "weekly", "daily" or "" (monthly); PATCH: absent keeps the stored value
			Namespace        string                 `json:"namespace,omitempty"`
			DontLogBodies    bool                   `json:"dont_log_bodies"`
			Metadata         map[string]interface{} `json:"metadata,omitempty"`
			// Governed metadata (Enterprise). nil = untouched; {} = clear.
			GovernedMetadata *map[string]interface{} `json:"governed_metadata,omitempty"`
			// Failover waterfall. On PATCH an absent key keeps the stored
			// value and an explicit null clears it.
			Failover *models.LLMFailover `json:"failover,omitempty"`
			// VendorWorkspaceID pins the vendor workspace (Anthropic:
			// anthropic-workspace-id). On PATCH an absent key keeps the stored
			// value and "" removes the pin.
			VendorWorkspaceID string `json:"vendor_workspace_id"`
			// PriceMultipliers overrides the vendor's price multiplier per
			// service tier ({"batch": 0.4}). On PATCH an absent key keeps the
			// stored value and null or {} removes the overrides.
			PriceMultipliers models.LLMPriceMultipliers `json:"price_multipliers"`
			// TracingContentModeMax caps the agent tracing content mode for
			// this LLM (Enterprise); "" is no cap. On PATCH an absent key
			// keeps the stored value.
			TracingContentModeMax string `json:"tracing_content_mode_max"`
			// TracingPropagationOptOut stops traceparent reaching this LLM's
			// upstream (default false: it is sent).
			TracingPropagationOptOut bool `json:"tracing_propagation_opt_out"`
			// VendorEndUserID sets the vendor's end-user field (OpenAI
			// safety_identifier, Anthropic metadata.user_id) to a keyed
			// hash of the request's subject (default false: the body is
			// sent as written). On PATCH an absent key keeps the stored
			// value.
			VendorEndUserID bool `json:"vendor_end_user_id"`
			// IdentityRequirements are what a request to this LLM needs
			// (Enterprise; TAS-123): min_assurance, require_subject,
			// max_delegation_depth, required_acr. Absent keeps the stored
			// ones, on PUT by external_id too; {} clears them.
			IdentityRequirements *models.IdentityRequirements `json:"identity_requirements,omitempty"`
			// AllowInternalHost is the admin-only "Allow internal host"
			// switch (its endpoint may be an internal address). Absent keeps
			// the stored value; a change by a non-admin is refused (403).
			AllowInternalHost *bool `json:"allow_internal_host"`
		} `json:"attributes"`
	} `json:"data"`
}

// PluginInput represents the input for plugin-related operations
// @Description Plugin input model
type PluginInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Name            string                 `json:"name"`
			Slug            string                 `json:"slug"`
			Description     string                 `json:"description"`
			Command         string                 `json:"command"`
			Checksum        string                 `json:"checksum,omitempty"`
			Config          map[string]interface{} `json:"config"`
			HookType        string                 `json:"hook_type"`
			IsActive        bool                   `json:"is_active"`
			Namespace       string                 `json:"namespace,omitempty"`
			PluginType      string                 `json:"plugin_type,omitempty"`
			OCIReference    string                 `json:"oci_reference,omitempty"`
			LoadImmediately bool                   `json:"load_immediately,omitempty"`
		} `json:"attributes"`
	} `json:"data"`
}

// LLMResponse represents the response for LLM-related operations
// @Description LLM response model
type LLMResponse struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	// Governed metadata (Enterprise): admin responses carry the raw values map and a
	// status; portal responses carry a display-ready [{key,label,type,value}] list.
	GovernedMetadata       interface{} `json:"governed_metadata,omitempty"`
	GovernedMetadataStatus string      `json:"governed_metadata_status,omitempty"`
	Attributes             struct {
		Name                     string                      `json:"name"`
		APIKey                   string                      `json:"api_key"`
		HasAPIKey                bool                        `json:"has_api_key"`
		CredentialStatus         string                      `json:"credential_status"`
		CredentialRef            string                      `json:"credential_ref,omitempty"`
		CredentialSource         string                      `json:"credential_source,omitempty"`
		APIEndpoint              string                      `json:"api_endpoint"`
		PrivacyScore             int                         `json:"privacy_score"`
		ShortDescription         string                      `json:"short_description"`
		LongDescription          string                      `json:"long_description"`
		LogoURL                  string                      `json:"logo_url"`
		Vendor                   string                      `json:"vendor"`
		Active                   bool                        `json:"active"`
		Filters                  []FilterResponse            `json:"filters"`
		DefaultModel             string                      `json:"default_model"`
		AllowedModels            []string                    `json:"allowed_models"`
		SelectableModels         []string                    `json:"selectable_models"`
		MonthlyBudget            *float64                    `json:"monthly_budget"`
		BudgetStartDate          *time.Time                  `json:"budget_start_date"`
		BudgetPeriod             string                      `json:"budget_period"`
		Namespace                string                      `json:"namespace"`
		DontLogBodies            bool                        `json:"dont_log_bodies"`
		Plugins                  []PluginResponse            `json:"plugins"`
		Metadata                 map[string]interface{}      `json:"metadata,omitempty"`
		Failover                 *models.LLMFailover         `json:"failover,omitempty"`
		VendorWorkspaceID        string                      `json:"vendor_workspace_id"`
		PriceMultipliers         models.LLMPriceMultipliers  `json:"price_multipliers"`
		TracingContentModeMax    string                      `json:"tracing_content_mode_max"`
		TracingPropagationOptOut bool                        `json:"tracing_propagation_opt_out"`
		VendorEndUserID          bool                        `json:"vendor_end_user_id"`
		IdentityRequirements     models.IdentityRequirements `json:"identity_requirements"`
		AllowInternalHost        bool                        `json:"allow_internal_host"`
		WorkspaceID              uint                        `json:"workspace_id"`
		ExternalRefAttributes
	} `json:"attributes"`
}

// CatalogueInput represents the input for catalogue-related operations
// @Description Catalogue input model
type CatalogueInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Name string `json:"name"`
		} `json:"attributes"`
	} `json:"data"`
}

// CatalogueResponse represents the response for catalogue-related operations
// @Description Catalogue response model
type CatalogueResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Name        string   `json:"name"`
		LLMNames    []string `json:"llm_names"`
		WorkspaceID uint     `json:"workspace_id,omitempty"`

		ExternalRefAttributes
	} `json:"attributes"`
}

// CatalogueLLMInput represents the input for adding an LLM to a catalogue
// @Description Catalogue-LLM relationship input model
type CatalogueLLMInput struct {
	Data struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"data"`
}

// GroupCatalogueInput represents the input for adding a catalogue to a group
// @Description Group-Catalogue relationship input model
type GroupCatalogueInput struct {
	Data struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"data"`
}

// UserAccessibleCataloguesResponse represents the response for user-accessible catalogues
// @Description User accessible catalogues response model
type UserAccessibleCataloguesResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Catalogues []CatalogueResponse `json:"catalogues"`
	} `json:"attributes"`
}

// TagInput represents the input for tag-related operations
// @Description Tag input model
type TagInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Name string `json:"name"`
		} `json:"attributes"`
	} `json:"data"`
}

// TagResponse represents the response for tag-related operations
// @Description Tag response model
type TagResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Name string `json:"name"`
	} `json:"attributes"`
}

// DatasourceInput represents the input for datasource-related operations
// @Description Datasource input model
type DatasourceInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Name             string   `json:"name"`
			ShortDescription string   `json:"short_description"`
			LongDescription  string   `json:"long_description"`
			Icon             string   `json:"icon"`
			Url              string   `json:"url"`
			PrivacyScore     int      `json:"privacy_score"`
			UserID           uint     `json:"user_id"`
			Tags             []string `json:"tags"`
			DBConnString     string   `json:"db_conn_string"`
			DBSourceType     string   `json:"db_source_type"`
			DBConnAPIKey     string   `json:"db_conn_api_key"`
			DBName           string   `json:"db_name"`
			EmbedVendor      string   `json:"embed_vendor"`
			EmbedUrl         string   `json:"embed_url"`
			EmbedAPIKey      string   `json:"embed_api_key"`
			EmbedModel       string   `json:"embed_model"`
			// EmbedderID links an embedder and takes precedence over the
			// embed_* fields (0 unlinks). Without it, the embed_* fields are
			// resolved to a matching embedder.
			EmbedderID *uint  `json:"embedder_id,omitempty"`
			Active     bool   `json:"active"`
			Namespace  string `json:"namespace"`
			// TracingContentModeMax caps the agent tracing content mode for
			// this datasource (Enterprise); "" is no cap, omitted keeps the
			// stored value on update.
			TracingContentModeMax *string `json:"tracing_content_mode_max,omitempty"`
			// Governed metadata (Enterprise). nil = untouched; {} = clear.
			GovernedMetadata *map[string]interface{} `json:"governed_metadata,omitempty"`
			// AllowInternalHost lets the datasource's own hosts be internal addresses
			// (the internal-address block stays on for everything else).
			// Administrators only; omitted keeps the stored value (w4e).
			AllowInternalHost *bool `json:"allow_internal_host,omitempty"`
			// IdentityRequirements are what a request to this datasource
			// needs (Enterprise; TAS-123). Absent keeps the stored ones, on
			// PUT by external_id too; {} clears them.
			IdentityRequirements *models.IdentityRequirements `json:"identity_requirements,omitempty"`
		} `json:"attributes"`
	} `json:"data"`
}

// DatasourceResponse represents the response for datasource-related operations
// @Description Datasource response model
type DatasourceResponse struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	// Governed metadata (Enterprise); see LLMResponse.
	GovernedMetadata       interface{} `json:"governed_metadata,omitempty"`
	GovernedMetadataStatus string      `json:"governed_metadata_status,omitempty"`
	Attributes             struct {
		Name             string              `json:"name"`
		ShortDescription string              `json:"short_description"`
		LongDescription  string              `json:"long_description"`
		Icon             string              `json:"icon"`
		Url              string              `json:"url"`
		PrivacyScore     int                 `json:"privacy_score"`
		UserID           uint                `json:"user_id"`
		Tags             []TagResponse       `json:"tags"`
		DBConnString     string              `json:"db_conn_string"`
		DBSourceType     string              `json:"db_source_type"`
		DBConnAPIKey     string              `json:"db_conn_api_key"`
		HasDBConnAPIKey  bool                `json:"has_db_conn_api_key"`
		DBName           string              `json:"db_name"`
		EmbedVendor      string              `json:"embed_vendor"`
		EmbedUrl         string              `json:"embed_url"`
		EmbedAPIKey      string              `json:"embed_api_key"`
		HasEmbedAPIKey   bool                `json:"has_embed_api_key"`
		EmbedModel       string              `json:"embed_model"`
		EmbedderID       *uint               `json:"embedder_id"`
		EmbedderName     string              `json:"embedder_name"`
		Active           bool                `json:"active"`
		Namespace        string              `json:"namespace"`
		Files            []FileStoreResponse `json:"files"`
		// Agent tracing content mode cap (Enterprise); "" is no cap.
		TracingContentModeMax string `json:"tracing_content_mode_max"`
		// AllowInternalHost: the datasource's own host may be an internal
		// address (an administrator's switch).
		AllowInternalHost bool `json:"allow_internal_host"`
		// IdentityRequirements are what a request to the datasource needs
		// (Enterprise; TAS-123).
		IdentityRequirements models.IdentityRequirements `json:"identity_requirements"`
		// WorkspaceID is the Workspace that owns the datasource (admin
		// responses).
		WorkspaceID uint `json:"workspace_id,omitempty"`
		ExternalRefAttributes
	} `json:"attributes"`
}

// DataCatalogueInput represents the input for data catalogue-related operations
// @Description Data Catalogue input model
type DataCatalogueInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Name             string `json:"name"`
			ShortDescription string `json:"short_description"`
			LongDescription  string `json:"long_description"`
			Icon             string `json:"icon"`
		} `json:"attributes"`
	} `json:"data"`
}

// DataCatalogueResponse represents the response for data catalogue-related operations
// @Description Data Catalogue response model
type DataCatalogueResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Name             string               `json:"name"`
		ShortDescription string               `json:"short_description"`
		LongDescription  string               `json:"long_description"`
		Icon             string               `json:"icon"`
		Datasources      []DatasourceResponse `json:"datasources"`
		Tags             []TagResponse        `json:"tags"`
		WorkspaceID      uint                 `json:"workspace_id,omitempty"`

		ExternalRefAttributes
	} `json:"attributes"`
}

// DataCatalogueTagInput represents the input for adding a tag to a data catalogue
// @Description Data Catalogue-Tag relationship input model
type DataCatalogueTagInput struct {
	Data struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"data"`
}

// DataCatalogueDatasourceInput represents the input for adding a datasource to a data catalogue
// @Description Data Catalogue-Datasource relationship input model
type DataCatalogueDatasourceInput struct {
	Data struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"data"`
}

// CredentialInput represents the input for credential-related operations
// @Description Credential input model
type CredentialInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			KeyID  string `json:"key_id"`
			Secret string `json:"secret"`
			Active bool   `json:"active"`
		} `json:"attributes"`
	} `json:"data"`
}

// CredentialResponse represents the response for credential-related operations
// @Description Credential response model
type CredentialResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		KeyID  string `json:"key_id"`
		Secret string `json:"secret"`
		Active bool   `json:"active"`
	} `json:"attributes"`
}

// PluginResourceInput represents plugin resources to associate with an app
type PluginResourceInput struct {
	PluginID         uint     `json:"plugin_id"`
	ResourceTypeSlug string   `json:"resource_type_slug"`
	InstanceIDs      []string `json:"instance_ids"`
}

// PluginResourceOutput represents plugin resources in an app response
type PluginResourceOutput struct {
	PluginID         uint     `json:"plugin_id"`
	ResourceTypeSlug string   `json:"resource_type_slug"`
	ResourceTypeName string   `json:"resource_type_name"`
	InstanceIDs      []string `json:"instance_ids"`
}

// AppInput represents the input for app-related operations
// @Description App input model
type AppInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Name            string                 `json:"name"`
			Description     string                 `json:"description"`
			UserID          uint                   `json:"user_id"`
			DatasourceIDs   []uint                 `json:"datasource_ids"`
			LLMIDs          []uint                 `json:"llm_ids"`
			ToolIDs         []uint                 `json:"tool_ids"`
			MonthlyBudget   *float64               `json:"monthly_budget"`
			BudgetStartDate *time.Time             `json:"budget_start_date"`
			BudgetPeriod    *string                `json:"budget_period,omitempty"` // "monthly", "weekly", "daily" or "" (unset: the team's period, else monthly); omitted keeps the stored value
			Namespace       string                 `json:"namespace,omitempty"`
			Metadata        map[string]interface{} `json:"metadata,omitempty"`
			PluginResources []PluginResourceInput  `json:"plugin_resources,omitempty"`
			// MCPServerIDs binds Tyk-managed MCP servers (Enterprise). Omitted
			// leaves the bindings unchanged on update; an empty list clears them.
			MCPServerIDs *[]uint `json:"mcp_server_ids,omitempty"`
			// ModelRouterIDs grants Model Routers (Enterprise). Omitted leaves
			// the grants unchanged on update; an empty list clears them.
			ModelRouterIDs *[]uint `json:"model_router_ids,omitempty"`
			// SemanticRouterIDs grants Semantic Routers (Enterprise), with
			// the same omitted/empty rules.
			SemanticRouterIDs *[]uint `json:"semantic_router_ids,omitempty"`
			// IsActive is the live switch. Omitted = unchanged on update, live
			// on create (unless the caller lacks apps:publish, in which case
			// the app is created inactive). Setting it needs apps:publish.
			IsActive *bool `json:"is_active,omitempty"`
			// TeamID attributes the App to a team (Enterprise team budgets).
			// Omitted = the owner's budget team on create, unchanged on update.
			TeamID *uint `json:"team_id,omitempty"`
			// ProjectID pins an ordinary App to a project for charging only
			// (Enterprise projects; needs apps:publish and projects:read).
			// Omitted = none on create, unchanged on update; null unpins.
			// A member App's project cannot change (409 managed_by_project).
			ProjectID *uint `json:"project_id,omitempty"`
			// Tracing overrides the global agent tracing settings for the
			// App (Enterprise). Omitted keeps the stored settings on update;
			// changing any of them needs traces:write. owner_may_view_content
			// must be false until the Portal trace views ship (400 if true).
			Tracing *models.AppTracingSettings `json:"tracing,omitempty"`
			// Kind is app (default) or agent, set on create; an update
			// may repeat it but never change it. OwnerType is user
			// (default) or, for an agent pinned to a project
			// (project_id), project; create only.
			Kind      *string `json:"kind,omitempty"`
			OwnerType *string `json:"owner_type,omitempty"`
			// AgentType and MinAssurance are an agent App's fields
			// (omitted = unchanged on update). min_assurance is key, jwt,
			// delegated, attested or "" (none). Setting it is Enterprise,
			// and refused while a Microgateway that would receive the App
			// cannot enforce it.
			AgentType    *string `json:"agent_type,omitempty"`
			MinAssurance *string `json:"min_assurance,omitempty"`
			// MayAssertSubject lets an agent App name the subject it acts
			// for in the X-Tyk-User-Id header, recorded as asserted.
			// AssertSubjectPattern says which: comma-separated exact values
			// and *@domain entries; "" allows any value. Only a full
			// administrator can change them.
			MayAssertSubject     *bool   `json:"may_assert_subject,omitempty"`
			AssertSubjectPattern *string `json:"assert_subject_pattern,omitempty"`
		} `json:"attributes"`
	} `json:"data"`
}

// AppTokenClientSummary is an App's token client binding as the Apps list
// shows it.
type AppTokenClientSummary struct {
	// ApprovalStatus is approved or pending (awaiting an approver).
	ApprovalStatus  string `json:"approval_status"`
	AutoProvisioned bool   `json:"auto_provisioned"`
	// Origin is wag for a client that registered with a Workload
	// Authorization Grant, else "". Issuer, TenantID and ClientID are who
	// the client is, exactly as stored: they come from its token, so show
	// characters that cannot be seen. Issuer is absent when it was deleted.
	Origin   string             `json:"origin"`
	Issuer   *TokenIssuerOption `json:"issuer,omitempty"`
	TenantID string             `json:"tenant_id"`
	ClientID string             `json:"client_id"`
}

// AppResponse represents the response for app-related operations
// @Description App response model
type AppResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Name         string `json:"name"`
		Description  string `json:"description"`
		UserID       uint   `json:"user_id"`
		CredentialID uint   `json:"credential_id"`
		// CredentialActive is the state of the app's credential, null when the
		// app has none, so the apps list can show it without a credentials fetch.
		CredentialActive *bool                  `json:"credential_active"`
		DatasourceIDs    []uint                 `json:"datasource_ids"`
		LLMIDs           []uint                 `json:"llm_ids"`
		ToolIDs          []uint                 `json:"tool_ids"`
		MonthlyBudget    *float64               `json:"monthly_budget"`
		BudgetStartDate  *time.Time             `json:"budget_start_date"`
		BudgetPeriod     string                 `json:"budget_period"`
		TeamID           *uint                  `json:"team_id"`
		// ProjectID and BudgetCode are the project the App's spend is
		// charged to (Enterprise projects), null and "" for none.
		// ManagedByProject marks a member App, managed by its project.
		ProjectID        *uint  `json:"project_id"`
		BudgetCode       string `json:"budget_code"`
		ManagedByProject bool   `json:"managed_by_project"`
		// Kind is app, project_member or agent; OwnerType user or
		// project. The agent fields are set for agent Apps only:
		// agent_status (active, suspended, revoked) is separate from
		// is_active, the credential's switch.
		Kind         string `json:"kind"`
		OwnerType    string `json:"owner_type"`
		AgentType    string `json:"agent_type,omitempty"`
		AgentStatus  string `json:"agent_status,omitempty"`
		MinAssurance string `json:"min_assurance,omitempty"`
		// MayAssertSubject and AssertSubjectPattern ("" is any value) are
		// which subjects an agent App may name in X-Tyk-User-Id.
		MayAssertSubject     bool   `json:"may_assert_subject,omitempty"`
		AssertSubjectPattern string `json:"assert_subject_pattern,omitempty"`
		IsActive         bool                   `json:"is_active"` // live switch (apps:publish)
		IsOrphaned       bool                   `json:"is_orphaned"`
		// TokenClient summarises the App's token client binding (TAS-51) in
		// the Apps list, for its badges; absent without one, and elsewhere.
		TokenClient *AppTokenClientSummary `json:"token_client,omitempty"`
		// AwaitingPortalApproval: an agent registered in the portal with a
		// SPIFFE ID, or in a project with a generated key, awaits an
		// approver. It is approved and rejected as a token client is.
		AwaitingPortalApproval bool `json:"awaiting_portal_approval,omitempty"`
		// AwaitingApproval: the agent waits for an administrator before it
		// serves, whatever agent_status says (a user's agent is stored as
		// active until then, a project's as suspended). Set in GET and
		// POST /apps, GET and PATCH /apps/{id}, and the answers of activate,
		// deactivate, suspend, reactivate and revoke; absent elsewhere.
		AwaitingApproval bool `json:"awaiting_approval,omitempty"`
		Metadata         map[string]interface{} `json:"metadata,omitempty"`
		Namespace        string                 `json:"namespace,omitempty"`
		// WorkspaceID is the Workspace that owns the App (Enterprise
		// Workspaces); a stored 0 reads as the Default.
		WorkspaceID uint `json:"workspace_id,omitempty"`
		PluginResources  []PluginResourceOutput `json:"plugin_resources,omitempty"`
		// Tyk-managed MCP servers bound to the app (Enterprise).
		MCPServerIDs []uint               `json:"mcp_server_ids"`
		MCPServers   []AppMCPServerOutput `json:"mcp_servers,omitempty"`
		// Model Routers the app is granted (Enterprise).
		ModelRouterIDs []uint                 `json:"model_router_ids"`
		ModelRouters   []AppModelRouterOutput `json:"model_routers,omitempty"`
		// Semantic Routers the app is granted (Enterprise).
		SemanticRouterIDs []uint                    `json:"semantic_router_ids"`
		SemanticRouters   []AppSemanticRouterOutput `json:"semantic_routers,omitempty"`
		// Agent tracing overrides (Enterprise).
		Tracing models.AppTracingSettings `json:"tracing"`
		// GuardrailCapability is the attested capability ("" = unattested,
		// treated as acting); set with PUT /apps/{id}/guardrail-capability.
		GuardrailCapability string `json:"guardrail_capability"`
		// GuardrailCapabilityReset is true on the response to a change that
		// cleared the attested capability (a resource change by someone who
		// is not a full administrator, on an App whose LLMs run guardrails).
		GuardrailCapabilityReset bool `json:"guardrail_capability_reset,omitempty"`
		ExternalRefAttributes
	} `json:"attributes"`
}

// LLMSettingsInput represents the input structure for creating or updating LLM settings
// @Description LLM settings input model
type LLMSettingsInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			ModelName         string                 `json:"model_name"`
			MaxLength         int                    `json:"max_length"`
			MaxTokens         int                    `json:"max_tokens"`
			Metadata          map[string]interface{} `json:"metadata"`
			MinLength         int                    `json:"min_length"`
			RepetitionPenalty float64                `json:"repetition_penalty"`
			Seed              int                    `json:"seed"`
			StopWords         []string               `json:"stop_words"`
			Temperature       float64                `json:"temperature"`
			TopK              int                    `json:"top_k"`
			TopP              float64                `json:"top_p"`
			SystemPrompt      string                 `json:"system_prompt"`
		} `json:"attributes"`
	} `json:"data"`
}

// LLMSettingsResponse represents the response structure for LLM settings
// @Description LLM settings response model
type LLMSettingsResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		ModelName         string                 `json:"model_name"`
		MaxLength         int                    `json:"max_length"`
		MaxTokens         int                    `json:"max_tokens"`
		Metadata          map[string]interface{} `json:"metadata"`
		MinLength         int                    `json:"min_length"`
		RepetitionPenalty float64                `json:"repetition_penalty"`
		Seed              int                    `json:"seed"`
		StopWords         []string               `json:"stop_words"`
		Temperature       float64                `json:"temperature"`
		TopK              int                    `json:"top_k"`
		TopP              float64                `json:"top_p"`
		SystemPrompt      string                 `json:"system_prompt"`
	} `json:"attributes"`
}

// ChatInput represents the input for chat-related operations
// @Description Chat input model
type ChatInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Name                string `json:"name"`
			Description         string `json:"description"`
			LLMSettingsID       uint   `json:"llm_settings_id"`
			LLMID               uint   `json:"llm_id"`
			GroupIDs            []uint `json:"group_ids"`
			FilterIDs           []uint `json:"filter_ids"`
			RagN                int    `json:"rag_n"`
			ToolSupport         bool   `json:"tool_support"`
			// RenderImages is "Render images in responses"; absent on an
			// update keeps the stored value, absent on create is false.
			RenderImages        *bool  `json:"render_images"`
			SystemPrompt        string `json:"system_prompt"`
			DefaultDataSourceID int    `json:"default_data_source_id"`
			DefaultToolIDs      []uint `json:"default_tool_ids"`
		} `json:"attributes"`
	} `json:"data"`
}

// ChatResponse represents the response for chat-related operations
// @Description Chat response model
type ChatResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Name                string                   `json:"name"`
		Description         string                   `json:"description"`
		LLMSettingsID       string                   `json:"llm_settings_id"`
		LLMID               string                   `json:"llm_id"`
		Groups              []GroupResponse          `json:"groups"`
		Filters             []FilterResponse         `json:"filters"`
		RagN                int                      `json:"rag_n"`
		ToolSupport         bool                     `json:"tool_support"`
		RenderImages        bool                     `json:"render_images"`
		SystemPrompt        string                   `json:"system_prompt"`
		DefaultDataSourceID int                      `json:"default_data_source_id"`
		DefaultDataSource   DatasourceResponse       `json:"default_data_source"`
		ExtraContext        []FileStoreResponse      `json:"extra_context"`
		DefaultTools        []ToolResponse           `json:"default_tools"`
		PromptTemplates     []PromptTemplateResponse `json:"prompt_templates"`
	} `json:"attributes"`
}

// ToolInput represents the input for tool-related operations
// @Description Tool input model
type ToolInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			ToolType    string `json:"tool_type"`
			// OASSpec must be the base64 encoding of a UTF-8 OpenAPI 3.x
			// document with a servers entry (and a supported auth scheme if it
			// declares any). Anything else, raw JSON or YAML included, is rejected
			// with a 400.
			OASSpec        string   `json:"oas_spec"`
			PrivacyScore   int      `json:"privacy_score"`
			AuthKey        string   `json:"auth_key"`
			AuthSchemaName string   `json:"auth_schema_name"`
			Operations     []string `json:"operations"`
			Namespace      string   `json:"namespace"`
			// Active is the live switch. Omitted = unchanged on update, live on
			// create (unless the caller lacks tools:publish, in which case the
			// tool is created inactive). Setting it needs tools:publish.
			Active *bool `json:"active,omitempty"`
			// Access methods. Omitted = unchanged on update; on create a new
			// tool is chat only (both off). Not accepted on client tools.
			RESTAccessEnabled *bool `json:"rest_access_enabled,omitempty"`
			MCPAccessEnabled  *bool `json:"mcp_access_enabled,omitempty"`
			// TracingContentModeMax caps the agent tracing content mode for
			// this tool (Enterprise); "" is no cap, omitted keeps the stored
			// value on update.
			TracingContentModeMax *string `json:"tracing_content_mode_max,omitempty"`
			// Governed metadata (Enterprise). nil = untouched; {} = clear.
			GovernedMetadata *map[string]interface{} `json:"governed_metadata,omitempty"`
			// AllowInternalHost lets the tool's own API hosts be internal addresses
			// (the internal-address block stays on for everything else).
			// Administrators only; omitted keeps the stored value (w4e).
			AllowInternalHost *bool `json:"allow_internal_host,omitempty"`
		} `json:"attributes"`
	} `json:"data"`
}

// ToolResponseAttributes is the attribute block of a ToolResponse.
type ToolResponseAttributes struct {
	Name           string              `json:"name"`
	Description    string              `json:"description"`
	ToolType       string              `json:"tool_type"`
	OASSpec        string              `json:"oas_spec"`
	PrivacyScore   int                 `json:"privacy_score"`
	Operations     []string            `json:"operations"`
	AuthKey        string              `json:"auth_key"`
	HasAuthKey     bool                `json:"has_auth_key"`
	AuthSchemaName string              `json:"auth_schema_name"`
	Active         bool                `json:"active"`
	Namespace      string              `json:"namespace"`
	FileStores     []FileStoreResponse `json:"file_stores"`
	Filters        []FilterResponse    `json:"filters"`
	Dependencies   []ToolResponse      `json:"dependencies"`
	// Agent tracing content mode cap (Enterprise); "" is no cap.
	TracingContentModeMax string `json:"tracing_content_mode_max"`
	// AllowInternalHost: the tool's own API hosts may be internal addresses
	// (an administrator's switch).
	AllowInternalHost bool `json:"allow_internal_host"`
	// WorkspaceID is the Workspace that owns the tool (admin responses).
	WorkspaceID uint `json:"workspace_id,omitempty"`

	// Flattened into the attributes; see toolGatewayAccess.
	ToolGatewayAccess
	ExternalRefAttributes
}

// ToolGatewayAccess describes how an App may reach a tool on the gateway. It
// is embedded, so its fields appear directly among the tool's attributes.
type ToolGatewayAccess struct {
	// Slug is the path segment the gateway serves the tool under. It is
	// computed server-side (with transliteration), so clients must not derive
	// it from the name.
	Slug string `json:"slug"`
	// Access methods. Chat is always available and is not listed.
	// AppGrantable is false for a chat-only tool, which cannot be bound to an
	// App.
	RESTAccessEnabled bool `json:"rest_access_enabled"`
	MCPAccessEnabled  bool `json:"mcp_access_enabled"`
	AppGrantable      bool `json:"app_grantable"`
	// Gateway URLs of the two access methods, built from TOOL_DISPLAY_URL (or
	// PROXY_URL) and the slug. Empty for client tools and when no base URL is
	// configured. They say where a method is served, not whether it is on.
	RESTEndpointURL string `json:"rest_endpoint_url"`
	MCPEndpointURL  string `json:"mcp_endpoint_url"`
}

// ToolResponse represents the response for tool-related operations
// @Description Tool response model
type ToolResponse struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	// Governed metadata (Enterprise); see LLMResponse.
	GovernedMetadata       interface{} `json:"governed_metadata,omitempty"`
	GovernedMetadataStatus string      `json:"governed_metadata_status,omitempty"`
	Attributes             ToolResponseAttributes `json:"attributes"`
}

// OperationsResponse represents the response for tool operations
// @Description Tool operations response model
type OperationsResponse struct {
	Operations []string `json:"operations"`
}

// OperationInput represents the input for adding or removing operations from a tool.
// The bare form {"operation": "<operationId>"} is accepted as well.
// @Description Operation input model
type OperationInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Operation string `json:"operation"`
		} `json:"attributes"`
	} `json:"data"`
	// Operation is the bare-form alternative to the data envelope above.
	Operation string `json:"operation,omitempty"`
}

// ModelPriceInput represents the input for model price-related operations
// @Description Model Price input model
type ModelPriceInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			ModelName string `json:"model_name"`
			Vendor    string `json:"vendor"`
			// Price per OUTPUT (completion) token, in currency units per single token (not per million). Values above 0.01 are rejected as a likely per-million figure.
			CPT float64 `json:"cpt"`
			// Price per INPUT (prompt) token, in currency units per single token (not per million). Values above 0.01 are rejected as a likely per-million figure.
			CPIT float64 `json:"cpit"`
			// Price per token written to the provider's prompt cache, per single token. Values above 0.01 are rejected.
			CacheWritePT float64 `json:"cache_write_pt"`
			// Price per token read from the provider's prompt cache, per single token. Values above 0.01 are rejected.
			CacheReadPT float64 `json:"cache_read_pt"`
			// Price per token written to the prompt cache with the 1 hour TTL (Anthropic, Bedrock) or the 12 hour TTL (OpenAI), per single token. 0 bills those writes at cache_write_pt. Values above 0.01 are rejected.
			CacheWrite1hPT float64 `json:"cache_write_1h_pt"`
			Currency       string  `json:"currency"`
		} `json:"attributes"`
	} `json:"data"`
}

// ModelPriceResponse represents the response for model price-related operations
// @Description Model Price response model
type ModelPriceResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		ModelName string `json:"model_name"`
		Vendor    string `json:"vendor"`
		// Price per OUTPUT (completion) token, in currency units per single token (not per million).
		CPT float64 `json:"cpt"`
		// Price per INPUT (prompt) token, in currency units per single token (not per million).
		CPIT float64 `json:"cpit"`
		// Price per token written to the provider's prompt cache, per single token.
		CacheWritePT float64 `json:"cache_write_pt"`
		// Price per token read from the provider's prompt cache, per single token.
		CacheReadPT float64 `json:"cache_read_pt"`
		// Price per token written to the prompt cache with the 1 hour TTL (Anthropic, Bedrock) or the 12 hour TTL (OpenAI), per single token. 0 bills those writes at cache_write_pt.
		CacheWrite1hPT float64 `json:"cache_write_1h_pt"`
		Currency       string  `json:"currency"`
		ExternalRefAttributes
	} `json:"attributes"`
	// Meta is set on the list response only.
	Meta *ModelPriceMeta `json:"meta,omitempty"`
}

// ModelPriceMeta is what the price list says about each price's history.
type ModelPriceMeta struct {
	// UnpricedRows is the number of chat records this price prices that were
	// recorded at no cost (before the model had a price): what
	// POST /model-prices/{id}/backfill would price.
	UnpricedRows int64 `json:"unpriced_rows"`
}

// BackfillModelPriceInput is the optional date range of a backfill, as
// inclusive dates (YYYY-MM-DD, UTC). Either may be omitted.
type BackfillModelPriceInput struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// BackfillModelPriceResponse reports a backfill of unpriced history.
type BackfillModelPriceResponse struct {
	Data struct {
		// RowsPriced is the number of chat records that were priced.
		RowsPriced int64              `json:"rows_priced"`
		ModelPrice ModelPriceResponse `json:"model_price"`
	} `json:"data"`
}

// VendorListResponse represents the response for vendor list operations
// @Description Vendor list response model
type VendorListResponse struct {
	Data []string `json:"data"`
}

// FilterInput represents the input for filter-related operations
// @Description Filter input model
type FilterInput struct {
	Data struct {
		Type       string                `json:"type"`
		Attributes FilterInputAttributes `json:"attributes"`
	} `json:"data"`
}

// FilterInputAttributes is the attribute block of a filter create or update
// request. It mirrors FilterAttributes, the response block.
// @Description Filter input attributes
type FilterInputAttributes struct {
	Name           string `json:"name"`
	Description    string `json:"description"`
	Script         []byte `json:"script"`
	ResponseFilter bool   `json:"response_filter"`
	Namespace      string `json:"namespace"`
	// Kind is "script" (default) or "guardrail".
	Kind string `json:"kind"`
	// Config is the guardrail configuration (provider, detectors,
	// action, ...) for a guardrail filter.
	Config map[string]interface{} `json:"config"`
	// Mode is "enforce" (default) or "log_only": the filter records what it
	// would have done and changes nothing.
	Mode string `json:"mode" enums:"enforce,log_only"`
}

// FilterAttributes is the attribute block of a filter response.
// @Description Filter attributes
type FilterAttributes struct {
	Name           string                 `json:"name"`
	Description    string                 `json:"description"`
	Script         []byte                 `json:"script"`
	ResponseFilter bool                   `json:"response_filter"`
	Namespace      string                 `json:"namespace"`
	Kind           string                 `json:"kind"`
	Config         map[string]interface{} `json:"config,omitempty"`
	// Mode is "enforce" or "log_only".
	Mode string `json:"mode" enums:"enforce,log_only"`
	// SomeEdgesWithoutLogOnlyFilters says that a connected Microgateway that
	// would get this filter predates log-only mode. While the filter is
	// log-only, no Microgateway in the namespace of such a one gets it. Set
	// where one filter is read or written, whatever its mode; left out of lists
	// and when it could not be checked.
	SomeEdgesWithoutLogOnlyFilters *bool `json:"some_edges_without_log_only_filters,omitempty"`
	// EdgesWithoutLogOnlyFilters lists those Microgateways, only for callers
	// who may list Microgateways (edges:read, as GET /edges).
	EdgesWithoutLogOnlyFilters []services.OlderProjectEdge `json:"edges_without_log_only_filters,omitempty"`
	// WorkspaceID is the Workspace that owns the filter.
	WorkspaceID uint `json:"workspace_id,omitempty"`
	ExternalRefAttributes
}

// FilterResponse represents the response for filter-related operations
// @Description Filter response model
type FilterResponse struct {
	Type       string           `json:"type"`
	ID         string           `json:"id"`
	Attributes FilterAttributes `json:"attributes"`
}

// FilterTestInput represents the input for testing a filter. A script filter
// sends Script; a guardrail filter sends Kind "guardrail" and Config, and the
// test performs a real call to the configured provider.
// @Description Filter test input model
type FilterTestInput struct {
	Script string                 `json:"script"`
	Kind   string                 `json:"kind"`
	Config map[string]interface{} `json:"config"`
	// FilterID names the saved filter this test belongs to. A guardrail config
	// whose connection holds $SECRET/ or $ENV/ references is only run when
	// its connection block matches that saved filter's, so the test endpoint
	// cannot be used to send a resolved secret to a caller-chosen endpoint.
	FilterID       uint                   `json:"filter_id"`
	ResponseFilter bool                   `json:"response_filter"`
	Input          map[string]interface{} `json:"input" binding:"required"`
}

// FilterTestOutput represents the output of a filter test execution
// @Description Filter test output model
type FilterTestOutput struct {
	Success bool                   `json:"success"`
	Output  map[string]interface{} `json:"output,omitempty"`
	Error   string                 `json:"error,omitempty"`
}

// ChatHistoryRecordInput represents the input for chat history record-related operations
// @Description Chat History Record input model
type ChatHistoryRecordInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			SessionID string `json:"session_id"`
			ChatID    uint   `json:"chat_id"`
			UserID    uint   `json:"user_id"`
			Name      string `json:"name"`
		} `json:"attributes"`
	} `json:"data"`
}

// ChatHistoryRecordResponse represents the response for chat history record-related operations
// @Description Chat History Record response model
type ChatHistoryRecordResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		SessionID string `json:"session_id"`
		ChatID    uint   `json:"chat_id"`
		UserID    uint   `json:"user_id"`
		Name      string `json:"name"`
	} `json:"attributes"`
}

// ChatHistoryRecordListResponse represents the response for listing chat history records
// @Description Chat History Record list response model
type ChatHistoryRecordListResponse struct {
	Data []ChatHistoryRecordResponse `json:"data"`
}

// ToolCatalogueInput represents the input for tool catalogue-related operations
// @Description Tool Catalogue input model
type ToolCatalogueInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Name             string `json:"name"`
			ShortDescription string `json:"short_description"`
			LongDescription  string `json:"long_description"`
			Icon             string `json:"icon"`
		} `json:"attributes"`
	} `json:"data"`
}

// ToolCatalogueResponse represents the response for tool catalogue-related operations
// @Description Tool Catalogue response model
type ToolCatalogueResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Name             string         `json:"name"`
		ShortDescription string         `json:"short_description"`
		LongDescription  string         `json:"long_description"`
		Icon             string         `json:"icon"`
		Tools            []ToolResponse `json:"tools"`
		Tags             []TagResponse  `json:"tags"`
		WorkspaceID      uint           `json:"workspace_id,omitempty"`

		ExternalRefAttributes
	} `json:"attributes"`
}

// ToolCatalogueToolInput represents the input for adding a tool to a tool catalogue
// @Description Tool Catalogue-Tool relationship input model
type ToolCatalogueToolInput struct {
	Data struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"data"`
}

// ToolCatalogueTagInput represents the input for adding a tag to a tool catalogue
// @Description Tool Catalogue-Tag relationship input model
type ToolCatalogueTagInput struct {
	Data struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"data"`
}

// GroupToolCatalogueInput represents the input for adding a tool catalogue to a group
// @Description Group-ToolCatalogue relationship input model
type GroupToolCatalogueInput struct {
	Data struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"data"`
}

// LoginInput represents the input for login operations
// @Description Login input model
type LoginInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		} `json:"attributes"`
	} `json:"data"`
}

// RegisterInput represents the input for registration operations
// @Description Register input model
type RegisterInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Email      string `json:"email"`
			Name       string `json:"name"`
			Password   string `json:"password"`
			WithPortal bool   `json:"with_portal"`
			WithChat   bool   `json:"with_chat"`
		} `json:"attributes"`
	} `json:"data"`
}

// ForgotPasswordInput represents the input for forgot password operations
// @Description Forgot Password input model
type ForgotPasswordInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Email string `json:"email"`
		} `json:"attributes"`
	} `json:"data"`
}

// ResetPasswordInput represents the input for reset password operations
// @Description Reset Password input model
type ResetPasswordInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Token    string `json:"token"`
			Password string `json:"password"`
		} `json:"attributes"`
	} `json:"data"`
}

// SetUserPasswordInput is the body of POST /users/{id}/password, an
// administrator setting another user's password.
// @Description Set user password input model
type SetUserPasswordInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Password string `json:"password"`
		} `json:"attributes"`
	} `json:"data"`
}

// VerifyEmailInput represents the input for email verification operations
// @Description Verify Email input model
type VerifyEmailInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Token string `json:"token"`
		} `json:"attributes"`
	} `json:"data"`
}

// ResendVerificationInput represents the input for resending verification email operations
// @Description Resend Verification input model
type ResendVerificationInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Email string `json:"email"`
		} `json:"attributes"`
	} `json:"data"`
}

// AuthResponse represents the response for successful authentication operations
// @Description Auth response model
type AuthResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Token string `json:"token"`
		User  struct {
			ID    string `json:"id"`
			Email string `json:"email"`
			Name  string `json:"name"`
		} `json:"user"`
	} `json:"attributes"`
}

// LoginResponse represents the response for successful login
// @Description Login response model
type LoginResponse struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Message string `json:"message"`
		} `json:"attributes"`
	} `json:"data"`
}

// RegisterResponse represents the response for successful registration
// @Description Register response model
type RegisterResponse struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Message string `json:"message"`
		} `json:"attributes"`
	} `json:"data"`
}

// LogoutResponse represents the response for successful logout
// @Description Logout response model
type LogoutResponse struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Message string `json:"message"`
		} `json:"attributes"`
	} `json:"data"`
}

// ForgotPasswordResponse represents the response for a successful forgot password request
// @Description ForgotPassword response model
type ForgotPasswordResponse struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Message string `json:"message"`
		} `json:"attributes"`
	} `json:"data"`
}

// ResetPasswordResponse represents the response for a successful password reset
// @Description ResetPassword response model
type ResetPasswordResponse struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Message string `json:"message"`
		} `json:"attributes"`
	} `json:"data"`
}

// VerifyEmailResponse represents the response for successful email verification
// @Description VerifyEmail response model
type VerifyEmailResponse struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Message string `json:"message"`
		} `json:"attributes"`
	} `json:"data"`
}

// ResendVerificationResponse represents the response for resending verification email
// @Description ResendVerification response model
type ResendVerificationResponse struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Message string `json:"message"`
		} `json:"attributes"`
	} `json:"data"`
}

// UserWithEntitlementsResponse represents the response for the current user with entitlements
// @Description User with entitlements response model
type UserWithEntitlementsResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Email        string `json:"email"`
		Name         string `json:"name"`
		IsAdmin      bool   `json:"is_admin"`
		IsSuperAdmin bool   `json:"is_super_admin"`
		// HasAdminAccess is true when the user holds at least one permission
		// and may therefore open the administration surface.
		HasAdminAccess bool `json:"has_admin_access"`
		// AdminNavHint tells the UI to show the admin navigation: the user
		// holds some permission, globally or within a Workspace. A UI hint
		// only: it is not is_admin, and nothing on the server authorizes on it.
		AdminNavHint bool `json:"admin_nav_hint"`
		// Permissions is the effective permission set; ["*"] for full admins.
		Permissions []string `json:"permissions"`
		// Roles lists the roles behind the permissions (Enterprise only).
		Roles []rbac.RoleSummary `json:"roles"`
		// RBACEnabled reports whether fine-grained roles are active.
		RBACEnabled bool `json:"rbac_enabled"`
		// Workspaces lists, per Workspace, the permissions the user holds
		// there through Workspace-scoped roles, for per-object UI gating
		// (Enterprise). Permissions above are global and cover every
		// Workspace.
		Workspaces []WorkspaceAccess `json:"workspaces"`
		// IsOwner: the user holds the Owner role (the Super Admin without
		// roles), and so may open the License page.
		IsOwner bool `json:"is_owner"`

		// Profile fields for the signed-in user's own menu. AccountType is
		// the legacy role label the users list shows as "role"; the key
		// itself is never included here (see POST /common/me/api-key/roll).
		AccountType               string     `json:"account_type"`
		AuthSource                string     `json:"auth_source"`
		HasAPIKey                 bool       `json:"has_api_key"`
		APIKeyLastUsedAt          *time.Time `json:"api_key_last_used_at"`
		NotificationsEnabled      bool       `json:"notifications_enabled"`
		EmailNotificationsEnabled bool       `json:"email_notifications_enabled"`
		// SSOAPIKeysAllowed is whether this user may hold an API key under
		// the ALLOW_SSO_USER_API_KEYS policy (always true for non-SSO users).
		SSOAPIKeysAllowed bool `json:"sso_api_keys_allowed"`

		UIOptions struct {
			ShowChat       bool `json:"show_chat"`
			ShowPortal     bool `json:"show_portal"`
			ShowSSOConfig  bool `json:"show_sso_config"`
			SkipQuickStart bool `json:"skip_quick_start"`
		} `json:"ui_options"`
		Entitlements struct {
			Catalogues     []CatalogueResponse     `json:"catalogues"`
			DataCatalogues []DataCatalogueResponse `json:"data_catalogues"`
			ToolCatalogues []ToolCatalogueResponse `json:"tool_catalogues"`
			Chats          []ChatResponse          `json:"chats"`
		} `json:"entitlements"`
	} `json:"attributes"`
}

// AppListResponse represents the response for listing apps
// @Description App list response model
type AppListResponse struct {
	Data []AppResponse `json:"data"`
	Meta struct {
		TotalCount int64 `json:"total_count"`
		TotalPages int   `json:"total_pages"`
		PageSize   int   `json:"page_size"`
		PageNumber int   `json:"page_number"`
	} `json:"meta"`
}

// AppDetailResponse represents the detailed response for app-related operations
// @Description App detail response model
type AppDetailResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Name            string           `json:"name"`
		Description     string           `json:"description"`
		UserID          uint             `json:"user_id"`
		CredentialID    uint             `json:"credential_id"`
		DatasourceIDs   []uint           `json:"datasource_ids"`
		LLMIDs          []uint           `json:"llm_ids"`
		ToolIDs         []uint           `json:"tool_ids"`
		MonthlyBudget   *float64         `json:"monthly_budget"`
		BudgetStartDate *time.Time       `json:"budget_start_date"`
		BudgetPeriod    string           `json:"budget_period"`
		TeamID          *uint            `json:"team_id"`
		// BudgetSource tells the portal where the budget came from: "team"
		// when the App's team hands out budgets from a pool, else empty.
		BudgetSource string `json:"budget_source,omitempty"`
		IsOrphaned   bool   `json:"is_orphaned"`
		IsActive        bool             `json:"is_active"`
		// AgentStatus (active, suspended, revoked) is set for an agent App only.
		AgentStatus string `json:"agent_status,omitempty"`
		Credential      CredentialDetail `json:"credential"`
		// MCPServerIDs / MCPServers mirror the list endpoint (serializeApp):
		// the portal app page mounts its "MCP access" section from them.
		MCPServerIDs []uint               `json:"mcp_server_ids"`
		MCPServers   []AppMCPServerOutput `json:"mcp_servers,omitempty"`
		// Model Routers the app is granted (Enterprise); the portal app page
		// shows their unified-ingress model strings.
		ModelRouterIDs []uint                 `json:"model_router_ids"`
		ModelRouters   []AppModelRouterOutput `json:"model_routers,omitempty"`
		// Semantic Routers the app is granted (Enterprise).
		SemanticRouterIDs []uint                    `json:"semantic_router_ids"`
		SemanticRouters   []AppSemanticRouterOutput `json:"semantic_routers,omitempty"`
	} `json:"attributes"`
}

// CredentialDetail represents the credential details
// @Description Credential detail model
type CredentialDetail struct {
	KeyID  string `json:"key_id"`
	Secret string `json:"secret"`
	Active bool   `json:"active"`
}

// CMessageResponse represents the response structure for a CMessage
// @Description CMessage response model
type CMessageResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Session   string    `json:"session"`
		Content   any       `json:"content"`
		CreatedAt time.Time `json:"created_at"`
		ChatID    uint      `json:"chat_id"`
	} `json:"attributes"`
}

// ProxyLogResponse represents the response structure for a proxy log entry
// @Description Proxy log response model
type ProxyLogResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		AppID        uint      `json:"app_id"`
		UserID       uint      `json:"user_id"`
		TimeStamp    time.Time `json:"time_stamp"`
		Vendor       string    `json:"vendor"`
		RequestBody  string    `json:"request_body"`
		ResponseBody string    `json:"response_body"`
		ResponseCode int       `json:"response_code"`
	} `json:"attributes"`
}

// PaginatedProxyLogs represents the paginated response for proxy logs
// @Description Proxy log list response model
type PaginatedProxyLogs struct {
	Data []ProxyLogResponse `json:"data"`
	Meta struct {
		TotalCount int64 `json:"total_count"`
		TotalPages int   `json:"total_pages"`
		PageSize   int   `json:"page_size"`
		PageNumber int   `json:"page_number"`
	} `json:"meta"`
}

// FrontendConfig holds front-end configuration settings
// @Description Front-end config model
type FrontendConfig struct {
	APIBaseURL           string `json:"apiBaseURL"`
	ProxyURL             string `json:"proxyURL"`
	ToolDisplayURL       string `json:"toolDisplayURL"`
	DataSourceDisplayURL string `json:"dataSourceDisplayURL"`
	// UnifiedRouterPath is the base path of the gateway's unified OpenAI-compatible
	// ingress ({base}/chat/completions), normalized as the proxy itself resolves it.
	// Empty when the ingress is disabled, so the portal hides it instead of
	// advertising an endpoint that would 404.
	UnifiedRouterPath string            `json:"unifiedRouterPath"`
	DefaultSignUpMode string            `json:"defaultSignUpMode"`
	TIBEnabled        bool              `json:"tibEnabled"`
	IsEnterprise      bool              `json:"is_enterprise"`
	DocsLinks         map[string]string `json:"docsLinks"`
	Branding          *BrandingConfig   `json:"branding,omitempty"`
	DocsEnabled       bool              `json:"docsEnabled"`
	DocsURL           string            `json:"docsURL,omitempty"`
	// AllowSSOUserAPIKeys mirrors ALLOW_SSO_USER_API_KEYS so the console can
	// hide key issuance for SSO-provisioned users instead of offering a
	// button that returns 403.
	AllowSSOUserAPIKeys bool `json:"allowSSOUserAPIKeys"`
	// ExternallyManagedReadOnly mirrors EXTERNALLY_MANAGED_READ_ONLY: the
	// console then offers no edit or delete for objects with a managed_by.
	// The API does not change.
	ExternallyManagedReadOnly bool `json:"externallyManagedReadOnly"`
	// BasePath is the path prefix the console is served under ("" for the
	// root), so it can build URLs and route under it.
	BasePath string `json:"basePath"`
	// AuthMode is "local" when Studio signs users in itself and "host" when
	// the application it is embedded in does; then LoginURL and LogoutURL
	// say where to send the user.
	AuthMode  string `json:"authMode"`
	LoginURL  string `json:"loginURL,omitempty"`
	LogoutURL string `json:"logoutURL,omitempty"`
	// CSRFTokenHeader and CSRFTokenURL say how the console obtains and
	// presents a CSRF token for cookie-authenticated writes.
	CSRFTokenHeader string `json:"csrfTokenHeader"`
	CSRFTokenURL    string `json:"csrfTokenURL"`
	// Chrome is "none" when the host application draws the navigation, and
	// the console then leaves out its top bar and drawers; "full" otherwise.
	Chrome string `json:"chrome"`
	// PasswordPolicy is the policy the server enforces on sign-up, reset
	// and admin user create, so every console form checks the same rules.
	PasswordPolicy auth.PasswordPolicy `json:"password_policy"`
}

// PluginPolicyResponse tells the console which plugin deployment types it
// may offer and whether OCI plugins must be signed. It is served to users
// who can read plugins, not on the public /auth/config: it describes the
// installation's supply-chain posture.
type PluginPolicyResponse struct {
	// PluginAllowedSources lists the plugin deployment types ("oci",
	// "file", "grpc") this installation accepts
	// (AI_STUDIO_PLUGIN_ALLOWED_SOURCES).
	PluginAllowedSources []string `json:"plugin_allowed_sources"`
	// OCIEnabled reports that OCI plugins can be fetched (an OCI cache
	// directory is configured), and OCIRequireSignature that they must be
	// signed.
	OCIEnabled          bool `json:"oci_enabled"`
	OCIRequireSignature bool `json:"oci_require_signature"`
}

// BrandingConfig holds branding customization settings for the frontend
type BrandingConfig struct {
	AppTitle         string `json:"app_title"`
	PrimaryColor     string `json:"primary_color"`
	SecondaryColor   string `json:"secondary_color"`
	BackgroundColor  string `json:"background_color"`
	CustomCSS        string `json:"custom_css"`
	HasCustomLogo    bool   `json:"has_custom_logo"`
	HasCustomFavicon bool   `json:"has_custom_favicon"`
}

// FileStoreInput represents the input for filestore-related operations
// @Description FileStore input model
type FileStoreInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			FileName    string `json:"file_name"`
			Description string `json:"description"`
			Content     string `json:"content"`
			Length      int    `json:"length"`
		} `json:"attributes"`
	} `json:"data"`
}

// FileStoreResponse represents the response for filestore-related operations
// @Description FileStore response model
type FileStoreResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		FileName        string    `json:"file_name"`
		Description     string    `json:"description"`
		Content         string    `json:"-"`
		Length          int       `json:"length"`
		LastProcessedOn time.Time `json:"last_processed_on"`
		// WorkspaceID is the Workspace that owns the entry (Enterprise
		// Workspaces); a stored 0 reads as the Default.
		WorkspaceID uint `json:"workspace_id,omitempty"`
	} `json:"attributes"`
}

// SecretInput represents the input for secret-related operations
// @Description Secret input model
type SecretInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Value   string `json:"value"`
			VarName string `json:"var_name"`
		} `json:"attributes"`
	} `json:"data"`
}

// SecretResponse represents the response for secret-related operations
// @Description Secret response model
type SecretResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Value   string `json:"value"`
		VarName string `json:"var_name"`
		// HasValue says whether the secret holds a non-empty value without
		// exposing it, so the list can flag a placeholder that was never
		// filled in.
		HasValue bool `json:"has_value"`
		// ReferencedBy lists the objects that read this secret through a
		// $SECRET/<name> reference. Always present, empty when nothing does.
		ReferencedBy []SecretReferenceResponse `json:"referenced_by"`
		// WorkspaceID is the Workspace that owns the secret.
		WorkspaceID uint `json:"workspace_id"`
		ExternalRefAttributes
	} `json:"attributes"`
}

// SecretReferenceResponse is one object that references a secret
// @Description Secret reference model
type SecretReferenceResponse struct {
	Type string `json:"type"`
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

// SecretListResponse represents the paginated response for listing secrets
// @Description Secret list response model
type SecretListResponse struct {
	Data []SecretResponse `json:"data"`
	Meta struct {
		TotalCount int64 `json:"total_count"`
		TotalPages int   `json:"total_pages"`
		PageSize   int   `json:"page_size"`
		PageNumber int   `json:"page_number"`
	} `json:"meta"`
}

// ProfileInput represents the input for creating/updating an SSO profile
// @Description Profile input model
type ProfileInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			ProfileID                 string                 `json:"profile_id"`
			Name                      string                 `json:"name"`
			OrgID                     string                 `json:"org_id"`
			ActionType                string                 `json:"action_type"`
			MatchedPolicyID           string                 `json:"matched_policy_id"`
			Type                      string                 `json:"type"`
			ProviderName              string                 `json:"provider_name"`
			CustomEmailField          string                 `json:"custom_email_field"`
			CustomUserIDField         string                 `json:"custom_user_id_field"`
			ProviderConfig            map[string]interface{} `json:"provider_config"`
			IdentityHandlerConfig     map[string]interface{} `json:"identity_handler_config"`
			ProviderConstraintsDomain string                 `json:"provider_constraints_domain"`
			ProviderConstraintsGroup  string                 `json:"provider_constraints_group"`
			ReturnURL                 string                 `json:"return_url"`
			DefaultUserGroupID        string                 `json:"default_user_group_id"`
			CustomUserGroupField      string                 `json:"custom_user_group_field"`
			UserGroupMapping          map[string]string      `json:"user_group_mapping"`
			UserGroupSeparator        string                 `json:"user_group_separator"`
			SSOOnlyForRegisteredUsers bool                   `json:"sso_only_for_registered_users"`
			// LinkExistingUsers lets a sign-in through this profile take
			// over an existing local account with the same email that no
			// profile has claimed. Omitted: false on create, unchanged on
			// update.
			LinkExistingUsers *bool `json:"link_existing_users"`
			// Provisioning defaults for users this profile creates. Pointers so
			// that an omitted field means "show" rather than "hide".
			NewUserShowPortal *bool `json:"new_user_show_portal"`
			NewUserShowChat   *bool `json:"new_user_show_chat"`
		} `json:"attributes"`
	} `json:"data"`
}

// ProfileResponse represents the response for an SSO profile
// @Description Profile response model
type ProfileResponse struct {
	Type       string `json:"type"`
	ID         uint   `json:"id"`
	Attributes struct {
		ProfileID                 string                 `json:"profile_id"`
		Name                      string                 `json:"name"`
		OrgID                     string                 `json:"org_id"`
		ActionType                string                 `json:"action_type"`
		MatchedPolicyID           string                 `json:"matched_policy_id"`
		Type                      string                 `json:"type"`
		ProviderName              string                 `json:"provider_name"`
		CustomEmailField          string                 `json:"custom_email_field"`
		CustomUserIDField         string                 `json:"custom_user_id_field"`
		ProviderConfig            map[string]interface{} `json:"provider_config"`
		IdentityHandlerConfig     map[string]interface{} `json:"identity_handler_config"`
		ProviderConstraintsDomain string                 `json:"provider_constraints_domain"`
		ProviderConstraintsGroup  string                 `json:"provider_constraints_group"`
		ReturnURL                 string                 `json:"return_url"`
		DefaultUserGroupID        string                 `json:"default_user_group_id"`
		CustomUserGroupField      string                 `json:"custom_user_group_field"`
		UserGroupMapping          map[string]string      `json:"user_group_mapping"`
		UserGroupSeparator        string                 `json:"user_group_separator"`
		SSOOnlyForRegisteredUsers bool                   `json:"sso_only_for_registered_users"`
		LinkExistingUsers         bool                   `json:"link_existing_users"`
		NewUserShowPortal         bool                   `json:"new_user_show_portal"`
		NewUserShowChat           bool                   `json:"new_user_show_chat"`
		SelectedProviderType      string                 `json:"selected_provider_type"`
		LoginURL                  string                 `json:"login_url"`
		CallbackURL               string                 `json:"callback_url"`
		FailureRedirectURL        string                 `json:"failure_redirect_url"`
		UseInLoginPage            bool                   `json:"use_in_login_page"`
	} `json:"attributes"`
}

// LoginPageProfileResponse is the sanitized SSO profile returned by the public,
// unauthenticated /login-sso-profile endpoint. It intentionally exposes only what
// the login page needs to render the SSO button — never provider_config,
// identity_handler_config, or any other credential-bearing fields.
// @Description Sanitized login page SSO profile model
type LoginPageProfileResponse struct {
	Type       string `json:"type"`
	ID         uint   `json:"id"`
	Attributes struct {
		ProfileID            string `json:"profile_id"`
		Name                 string `json:"name"`
		SelectedProviderType string `json:"selected_provider_type"`
		LoginURL             string `json:"login_url"`
		UseInLoginPage       bool   `json:"use_in_login_page"`
	} `json:"attributes"`
}

// ProfileListItem represents a simplified profile item for list responses
// @Description Profile list item model
type ProfileListItem struct {
	Type       string `json:"type"`
	ID         uint   `json:"id"`
	Attributes struct {
		Name           string    `json:"name"`
		ProfileID      string    `json:"profile_id"`
		ProfileType    string    `json:"profile_type"`
		ProviderType   string    `json:"provider_type"`
		UpdatedBy      string    `json:"updated_by"`
		UpdatedAt      time.Time `json:"updated_at"`
		UseInLoginPage bool      `json:"use_in_login_page"`
	} `json:"attributes"`
}

// ProfilesResponse represents the paginated response for listing profiles
// @Description Profiles list response model
type ProfilesResponse struct {
	Data []ProfileListItem `json:"data"`
	Meta struct {
		TotalCount int64 `json:"total_count"`
		TotalPages int   `json:"total_pages"`
		PageSize   int   `json:"page_size"`
		PageNumber int   `json:"page_number"`
	} `json:"meta"`
}

// DependencyInput represents the input for adding or removing a dependency
// @Description Dependency input model
type DependencyInput struct {
	Data struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"data"`
}

// DependencyListResponse represents the response for listing dependencies
// @Description Dependency list response model
type DependencyListResponse struct {
	Data []ToolResponse `json:"data"`
}

// PromptTemplateInput represents the input for prompt template-related operations
// @Description Prompt Template input model
type PromptTemplateInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Name   string `json:"name"`
			Prompt string `json:"prompt"`
			ChatID uint   `json:"chat_id"`
		} `json:"attributes"`
	} `json:"data"`
}

// PromptTemplateResponse represents the response for prompt template-related operations
// @Description Prompt Template response model
type PromptTemplateResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Name   string `json:"name"`
		Prompt string `json:"prompt"`
		ChatID uint   `json:"chat_id"`
	} `json:"attributes"`
}

type GroupUsersInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Members []uint `json:"members"`
		} `json:"attributes"`
	} `json:"data"`
}

type GroupListResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Name               string             `json:"name"`
		UserCount          int                `json:"user_count"`
		CatalogueCount     int                `json:"catalogue_count"`
		DataCatalogueCount int                `json:"data_catalogue_count"`
		ToolCatalogueCount int                `json:"tool_catalogue_count"`
		CatalogueNames     []string           `json:"catalogue_names"`
		DataCatalogueNames []string           `json:"data_catalogue_names"`
		ToolCatalogueNames []string           `json:"tool_catalogue_names"`
		Roles              []rbac.RoleSummary `json:"roles,omitempty"`

		ExternalRefAttributes
	} `json:"attributes"`
}

type GroupCataloguesRequest struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Catalogues     []uint `json:"catalogues"`
			DataCatalogues []uint `json:"data_catalogues"`
			ToolCatalogues []uint `json:"tool_catalogues"`
		} `json:"attributes"`
	} `json:"data"`
}
