package models

import (
	"errors"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/guardrails/templates"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

type App struct {
	gorm.Model
	ID              uint                   `json:"id" gorm:"primary_key"`

	// WorkspaceID is the Workspace that owns the object (Workspace); 0 reads
	// as the Default workspace (EffectiveWorkspaceID).
	WorkspaceID uint `json:"workspace_id" gorm:"not null;default:0;index"`

	// ExternalRef: the caller-defined external_id and managed_by
	// (external_ref.go).
	ExternalRef

	Name            string                 `json:"name"`
	Description     string                 `json:"description"`
	UserID          uint                   `json:"user_id" gorm:"foreignKey:ID"`
	CredentialID    uint                   `json:"credential_id" gorm:"index:idx_apps_credential_id"`
	Credential      Credential
	MonthlyBudget   *float64               `json:"monthly_budget" gorm:"column:monthly_budget"`
	BudgetStartDate *time.Time             `json:"budget_start_date" gorm:"column:budget_start_date"`
	// BudgetPeriod is how often the budget renews (budget.PeriodKind):
	// "monthly", "weekly" or "daily"; "" is unset, which is the team's
	// period for an App in a managed team and otherwise monthly.
	BudgetPeriod string `json:"budget_period" gorm:"size:16;not null;default:''"`
	IsOrphaned      bool                   `json:"is_orphaned" gorm:"default:false"`
	IsActive        bool                   `json:"is_active" gorm:"default:true"`
	// TeamID is the team (Group) the App's spend is attributed to, stamped
	// at creation (see ResolveBudgetTeam).
	TeamID *uint `json:"team_id" gorm:"index"`
	// ProjectID is the project the App's spend is charged to: a member App's
	// project (for good), or the project an administrator pinned an ordinary
	// App to. Written only by SetAppProject or the member App's insert
	// (keepProjectOnUpdate, KeepProjectID).
	ProjectID *uint `json:"project_id" gorm:"index:idx_apps_project_id"`
	// ManagedByProject marks a member App, created when its owner joined
	// ProjectID; it changes only through its project (ErrManagedByProject).
	ManagedByProject bool `json:"managed_by_project" gorm:"not null;default:false"`
	// Kind is app, project_member (ManagedByProject) or agent; it is set
	// on insert and never changes (keepProjectOnUpdate). OwnerType says
	// who owns the App: its user (UserID) or, for an agent App only, its
	// project (ProjectID). See app_kind.go.
	Kind      string `json:"kind" gorm:"size:16;not null;default:'app';index:idx_apps_kind"`
	OwnerType string `json:"owner_type" gorm:"size:16;not null;default:'user'"`
	// Agent fields, empty unless Kind is agent. AgentStatus is the agent's
	// lifecycle (active, suspended, revoked), separate from IsActive, which
	// switches the App's credential on and off; revoked is final. The
	// request paths that refuse a suspended or revoked agent come with
	// znqr.12 (edges) and znqr.41 (suspension push). MinAssurance is the
	// least identity assurance a call made as this agent must carry ("" =
	// no minimum).
	AgentType    string `json:"agent_type,omitempty" gorm:"size:64;not null;default:''"`
	AgentStatus  string `json:"agent_status,omitempty" gorm:"size:16;not null;default:''"`
	MinAssurance string `json:"min_assurance,omitempty" gorm:"size:32;not null;default:''"`
	// MayAssertSubject lets the agent name the subject it acts for in
	// X-Tyk-User-Id (identity contract R9), and AssertSubjectPattern says
	// which (authidentity.NormalizeSubjectPattern; "" is any value). Only a
	// full administrator sets them.
	MayAssertSubject     bool   `json:"may_assert_subject,omitempty" gorm:"not null;default:false"`
	AssertSubjectPattern string `json:"assert_subject_pattern,omitempty" gorm:"size:1024;not null;default:''"`
	Metadata        map[string]interface{} `json:"metadata,omitempty" gorm:"serializer:json"`
	// Hub-and-Spoke Configuration
	Namespace   string       `json:"namespace" gorm:"default:'';index:idx_app_namespace"`
	Datasources []Datasource `json:"datasources" gorm:"many2many:app_datasources;"`
	LLMs        []LLM        `json:"llms" gorm:"many2many:app_llms;"`
	Tools       []Tool       `json:"tools" gorm:"many2many:app_tools;"`
	// MCPServers are Tyk-managed MCP servers the App may reach (Enterprise);
	// serialised by the App handlers, never through this struct.
	MCPServers []MCPServer `json:"-" gorm:"many2many:app_mcp_servers;"`
	// ModelRouters the App may call (Enterprise). A router grant lets the App
	// reach every LLM the router can pick, but only through the router;
	// serialised by the App handlers, never through this struct.
	ModelRouters []ModelRouter `json:"-" gorm:"many2many:app_model_routers;"`
	// SemanticRouters the App may call (Enterprise), granted like ModelRouters.
	SemanticRouters []SemanticRouter `json:"-" gorm:"many2many:app_semantic_routers;"`
	Tags        []Tag        `json:"tags" gorm:"many2many:app_tags;"`
	// Tracing overrides the global agent tracing settings for this App
	// (Enterprise; see AppTracingSettings).
	Tracing AppTracingSettings `json:"tracing" gorm:"type:json"`
	// GuardrailCapability is what a full administrator attests the App can
	// do (a guardrails.Capability: "", read_only, read_tools, acting). It
	// bounds how far guardrail exceptions may soften a verdict; "" is
	// unattested and treated as acting. Set only through
	// Service.SetAppGuardrailCapability.
	GuardrailCapability string `json:"guardrail_capability" gorm:"size:16;default:''"`
	// GuardrailCapabilityResetBy and GuardrailCapabilityResetAt record the
	// last time a change to the App's tools, datasources, MCP servers or
	// plugin resources by someone other than a full administrator cleared
	// the attestation, on an App whose LLMs run guardrails (a quiet reset
	// leaves them empty). ResetBy is nil when no user is known (a plugin).
	// Cleared when the capability is attested again.
	GuardrailCapabilityResetBy *uint      `json:"guardrail_capability_reset_by"`
	GuardrailCapabilityResetAt *time.Time `json:"guardrail_capability_reset_at"`
	// GuardrailsChangedAt is when a change to the App last changed what the
	// pushed configuration says about its guardrails; nil for never. Each
	// statement that gives GuardrailCapability another value writes it too, and
	// MarkAppGuardrails does when the App comes or goes. The pending changes
	// list goes by it.
	GuardrailsChangedAt *time.Time `json:"-"`
	// PluginResources are the App's plugin resource grants, once
	// LoadAppPluginResources has read them for an App that is sent to an edge
	// (PluginResourcesLoaded). No gorm association: AppPluginResource.App would
	// lose its foreign key.
	PluginResources       []AppPluginResource `json:"-" gorm:"-"`
	PluginResourcesLoaded bool                `json:"-" gorm:"-"`
	// GuardrailCapabilityReset is not stored: the service sets it on the App
	// it returns when that call reset the capability visibly.
	GuardrailCapabilityReset bool `json:"-" gorm:"-"`
	// GuardrailCapabilitySettled is not stored: SettleAppGuardrailCapabilities
	// has made GuardrailCapability safe to send with the grants loaded here.
	GuardrailCapabilitySettled bool `json:"-" gorm:"-"`

	// BudgetLogOnly is not stored: whether the App's own budget is in log-only
	// mode. nil until ReadAppBudgetModes has read it.
	BudgetLogOnly *bool `json:"-" gorm:"-"`
}

// AppGuardedColumns are never written by a save of the whole App, which
// could write back a stale value loaded before an administrator changed it.
// Only the guardrail capability service (Service.SetAppGuardrailCapability
// and the reset on a resource change), MarkAppGuardrails and
// SetAppSubjectAssertion write them.
var AppGuardedColumns = []string{"guardrail_capability", "guardrail_capability_reset_by", "guardrail_capability_reset_at",
	"guardrails_changed_at",
	"may_assert_subject", "assert_subject_pattern"}

type Apps []App

// Note: Everything is mostly unchanged from your existing code
// NewApp creates a new App instance
func NewApp() *App {
	return &App{}
}

// Create a new app
func (a *App) Create(db *gorm.DB) error {
	if a.CredentialID == 0 {
		credential, err := NewCredential()
		if err != nil {
			return err
		}
		if err := credential.Create(db); err != nil {
			return err
		}
		a.CredentialID = credential.ID
	}
	return db.Create(a).Error
}

// Get an app by ID
func (a *App) Get(db *gorm.DB, id uint) error {
	return db.Preload("Credential").Preload("Datasources").Preload("LLMs").Preload("Tools").Preload("MCPServers").Preload("ModelRouters").Preload("SemanticRouters").Preload("Tags").First(a, id).Error
}

// Update an existing app. The columns an administrator decides
// (AppGuardedColumns) and the agent status (SetAgentStatus) are left alone.
func (a *App) Update(db *gorm.DB) error {
	omit := make([]string, 0, len(AppGuardedColumns)+1)
	omit = append(append(omit, AppGuardedColumns...), "agent_status")
	return db.Omit(omit...).Save(a).Error
}

// TouchApps moves updated_at of the Apps a grant of which changed: the
// changes-only credential sync (pkg/credsync) goes by it. No hooks, and
// nothing else of the App is written.
func TouchApps(tx *gorm.DB, ids ...uint) error {
	for chunk := range slices.Chunk(ids, IDsPerQuery) {
		if err := tx.Model(&App{}).Where("id IN ?", chunk).UpdateColumn("updated_at", time.Now()).Error; err != nil {
			return err
		}
	}
	return nil
}

// LockApps locks the rows of the live Apps with these ids, in id order, as
// every change that takes several Apps does. Call it before their grants are
// written. A no-op on SQLite, which has one writer.
func LockApps(tx *gorm.DB, ids []uint) error {
	if tx.Dialector.Name() != "postgres" || len(ids) == 0 {
		return nil
	}
	var locked []uint
	return tx.Model(&App{}).Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id IN ?", ids).Order("id").Pluck("id", &locked).Error
}

// touchAppsOf is TouchApps for the Apps that hold id, by the join table, whose
// grants of it are about to be deleted.
func touchAppsOf(tx *gorm.DB, table, column string, id uint) error {
	var ids []uint
	if err := tx.Table(table).Where(column+" = ?", id).Order("app_id").Pluck("app_id", &ids).Error; err != nil {
		return err
	}
	if err := LockApps(tx, ids); err != nil {
		return err
	}
	return TouchApps(tx, ids...)
}

// MarkAppGuardrails records that an App is about to leave the pushed
// configuration, or has just joined it: it is switched off or on, or deleted.
// Its row must be live and switched on when this is called. Only an App with
// an attested guardrail capability, or an approved guardrail exception or
// prompt template, is marked: those are the parts of an App that wait for a
// push, and they come and go with it.
func MarkAppGuardrails(tx *gorm.DB, id uint) error {
	approved := func(model any, status string) *gorm.DB {
		return tx.Session(&gorm.Session{NewDB: true}).Model(model).Select("1").Where("app_id = ? AND status = ?", id, status)
	}
	var n int64
	if err := tx.Model(&App{}).Where("id = ? AND is_active = ?", id, true).
		Where("guardrail_capability <> '' OR EXISTS (?) OR EXISTS (?)",
			approved(&GuardrailException{}, GuardrailExceptionApproved), approved(&AppPromptTemplate{}, templates.StatusApproved)).
		Count(&n).Error; err != nil || n == 0 {
		return err // no write at all for the others
	}
	return tx.Model(&App{}).Where("id = ?", id).UpdateColumn("guardrails_changed_at", time.Now()).Error
}

// Delete an app, its identity bindings (a soft-deleted App must not
// keep its clients) and the counts of its integrity alerts.
func (a *App) Delete(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := DeleteAppBindings(tx, a.ID); err != nil {
			return err
		}
		if err := deleteIntegrityAlertLimits(tx, a.ID); err != nil {
			return err
		}
		return tx.Delete(a).Error
	})
}

// GetID returns the app ID
func (a *App) GetID() uint {
	return a.ID
}

// GetByUserID gets all apps a specific user owns (UserOwnedApps: not the
// project-owned Apps they created)
func (a *App) GetByUserID(db *gorm.DB, userID uint) ([]App, error) {
	var apps []App
	err := db.Scopes(UserOwnedApps(userID)).Preload("Credential").Preload("Tools").Preload("MCPServers").Preload("ModelRouters").Preload("SemanticRouters").Preload("Tags").Find(&apps).Error
	return apps, err
}

// GetByName gets an app by its name
func (a *App) GetByName(db *gorm.DB, name string) error {
	return db.Where("name = ?", name).Preload("Credential").Preload("Tools").Preload("MCPServers").Preload("ModelRouters").Preload("SemanticRouters").Preload("Tags").First(a).Error
}

// GetByCredentialID gets an app by its credential ID
func (a *App) GetByCredentialID(db *gorm.DB, credentialID uint) error {
	return db.Where("credential_id = ?", credentialID).Preload("Credential").Preload("Datasources").Preload("LLMs").Preload("Tools").Preload("MCPServers").Preload("ModelRouters").Preload("SemanticRouters").Preload("Tags").First(a).Error
}

// ActivateCredential activates the credential associated with the app
func (a *App) ActivateCredential(db *gorm.DB) error {
	if a.CredentialID == 0 {
		return errors.New("no credential associated with this app")
	}
	credential := &Credential{ID: a.CredentialID}
	if err := credential.Get(db, a.CredentialID); err != nil {
		return err
	}
	return credential.Activate(db)
}

// DeactivateCredential deactivates the credential associated with the app
func (a *App) DeactivateCredential(db *gorm.DB) error {
	if a.CredentialID == 0 {
		return errors.New("no credential associated with this app")
	}
	var credential Credential
	if err := db.First(&credential, a.CredentialID).Error; err != nil {
		return err
	}
	return credential.Deactivate(db)
}

// AddDatasource adds a datasource to the app
func (a *App) AddDatasource(db *gorm.DB, datasource *Datasource) error {
	return db.Model(a).Association("Datasources").Append(datasource)
}

// RemoveDatasource removes a datasource from the app
func (a *App) RemoveDatasource(db *gorm.DB, datasource *Datasource) error {
	return db.Model(a).Association("Datasources").Delete(datasource)
}

// AddLLM adds an LLM to the app
func (a *App) AddLLM(db *gorm.DB, llm *LLM) error {
	return db.Model(a).Association("LLMs").Append(llm)
}

// RemoveLLM removes an LLM from the app
func (a *App) RemoveLLM(db *gorm.DB, llm *LLM) error {
	return db.Model(a).Association("LLMs").Delete(llm)
}

// AddTool adds a tool to the app
func (a *App) AddTool(db *gorm.DB, tool *Tool) error {
	// Without the Apps Tool.Get loaded: Append would save those too, and so
	// wait for the edit of any other App that holds the tool.
	apps := tool.Apps
	tool.Apps = nil
	defer func() { tool.Apps = apps }()
	return db.Model(a).Association("Tools").Append(tool)
}

// RemoveTool removes a tool from the app
func (a *App) RemoveTool(db *gorm.DB, tool *Tool) error {
	return db.Model(a).Association("Tools").Delete(tool)
}

// AddTags adds tags to an app
func (a *App) AddTags(db *gorm.DB, tagNames []string) error {
	for _, tagName := range tagNames {
		var tag Tag
		if err := db.Where("name = ?", tagName).FirstOrCreate(&tag, Tag{Name: tagName}).Error; err != nil {
			return err
		}
		if err := db.Model(a).Association("Tags").Append(&tag); err != nil {
			return err
		}
	}
	return nil
}

// RemoveTags removes tags from an app
func (a *App) RemoveTags(db *gorm.DB, tagNames []string) error {
	for _, tagName := range tagNames {
		var tag Tag
		if err := db.Where("name = ?", tagName).First(&tag).Error; err != nil {
			return err
		}
		if err := db.Model(a).Association("Tags").Delete(&tag); err != nil {
			return err
		}
	}
	return nil
}

// GetDatasources retrieves all datasources associated with the app
func (a *App) GetDatasources(db *gorm.DB) error {
	return db.Model(a).Association("Datasources").Find(&a.Datasources)
}

// GetTools retrieves all tools associated with the app
func (a *App) GetTools(db *gorm.DB) ([]Tool, error) {
	err := db.Model(a).Association("Tools").Find(&a.Tools)
	return a.Tools, err
}

// GetLLMs retrieves LLMs associated with the app with pagination support
func (a *App) GetLLMs(db *gorm.DB, pageSize, pageNumber int, all bool) ([]LLM, int64, int, error) {
	var llms []LLM
	var totalCount int64
	var totalPages int

	totalCount = db.Model(a).Association("LLMs").Count()
	totalPages = int(totalCount) / pageSize
	if int(totalCount)%pageSize != 0 {
		totalPages++
	}

	if all {
		if err := db.Model(a).Association("LLMs").Find(&llms); err != nil {
			return nil, 0, 0, err
		}
	} else {
		offset := (pageNumber - 1) * pageSize
		if err := db.Preload("LLMs", func(db *gorm.DB) *gorm.DB {
			return db.Offset(offset).Limit(pageSize)
		}).First(a).Error; err != nil {
			return nil, 0, 0, err
		}
		llms = a.LLMs
	}

	return llms, totalCount, totalPages, nil
}

// List returns all apps
func (a *App) List(db *gorm.DB) (Apps, error) {
	var apps Apps
	err := db.Preload("Credential").Preload("Tools").Preload("MCPServers").Preload("ModelRouters").Preload("SemanticRouters").Preload("Tags").Find(&apps).Error
	return apps, err
}

// ErrInvalidAppSort is returned by the App lists for a sort that is not
// one of AppSortColumns; the API answers it with 400.
var ErrInvalidAppSort = errors.New("sort must be one of id, name, description, user_id, monthly_budget, workspace_id, kind, is_active, created_at, updated_at, project_id, agent_type, agent_status, min_assurance, with an optional leading - for descending")

// appSortColumns are the App columns a list may sort by. The sort value
// reaches ORDER BY, which gorm does not parameterise, so anything else is
// refused rather than passed through.
var appSortColumns = map[string]bool{
	"id": true, "name": true, "description": true, "user_id": true, "monthly_budget": true,
	"workspace_id": true, "kind": true, "is_active": true, "created_at": true, "updated_at": true,
	"project_id": true, "agent_type": true, "agent_status": true, "min_assurance": true,
}

// AppSortOrder returns the ORDER BY clause for an App list's sort value: a
// column of appSortColumns with an optional leading '-' for descending,
// qualified with the apps table so joins stay unambiguous, then by id so
// pages of rows that tie (an agent type, a project) do not overlap. Empty
// sorts by id.
func AppSortOrder(sort string) (string, error) {
	if sort == "" {
		return "apps.id ASC", nil
	}
	column, direction := sort, "ASC"
	if column[0] == '-' {
		column, direction = column[1:], "DESC"
	}
	if !appSortColumns[column] {
		return "", ErrInvalidAppSort
	}
	if column == "id" {
		return "apps.id " + direction, nil
	}
	return "apps." + column + " " + direction + ", apps.id ASC", nil
}

// ListWithPagination returns a paginated list of apps
func (a *Apps) ListWithPagination(db *gorm.DB, pageSize int, pageNumber int, all bool, sort string) (int64, int, error) {
	var totalCount int64
	query := db.Model(&App{})

	order, err := AppSortOrder(sort)
	if err != nil {
		return 0, 0, err
	}
	query = query.Order(order)

	if err := query.Count(&totalCount).Error; err != nil {
		return 0, 0, err
	}

	totalPages := 0
	if totalCount > 0 {
		if all {
			totalPages = 1
		} else {
			totalPages = int(totalCount) / pageSize
			if int(totalCount)%pageSize != 0 {
				totalPages++
			}
		}
	}

	if !all {
		offset := (pageNumber - 1) * pageSize
		query = query.Offset(offset).Limit(pageSize)
	}

	err = query.Preload("Credential").Preload("Datasources").Preload("LLMs").Preload("Tools").Preload("MCPServers").Preload("ModelRouters").Preload("SemanticRouters").Preload("Tags").Find(a).Error
	return totalCount, totalPages, err
}

// ListWithFilters returns a paginated list of apps with namespace, active status, and owner filtering
func (a *Apps) ListWithFilters(db *gorm.DB, pageSize int, pageNumber int, all bool, sort, namespace string, isActive *bool, userID *uint) (int64, int, error) {
	var totalCount int64
	query := db.Model(&App{})

	// Apply namespace filtering
	if namespace == "__ALL_NAMESPACES__" || namespace == "" {
		// No namespace filtering - return apps from all namespaces
		// No additional WHERE clause needed
	} else {
		// Specific namespace: only apps in specified namespace
		query = query.Where("namespace = ?", namespace)
	}

	// Apply is_active filtering
	if isActive != nil {
		query = query.Where("is_active = ?", *isActive)
	}

	// Apply user_id (owner) filtering
	if userID != nil {
		query = query.Where("user_id = ?", *userID)
	}

	order, err := AppSortOrder(sort)
	if err != nil {
		return 0, 0, err
	}
	query = query.Order(order)

	if err := query.Count(&totalCount).Error; err != nil {
		return 0, 0, err
	}

	totalPages := 0
	if totalCount > 0 {
		if all {
			totalPages = 1
		} else {
			totalPages = int(totalCount) / pageSize
			if int(totalCount)%pageSize != 0 {
				totalPages++
			}
		}
	}

	if !all {
		offset := (pageNumber - 1) * pageSize
		query = query.Offset(offset).Limit(pageSize)
	}

	err = query.Preload("Credential").Preload("Datasources").Preload("LLMs").Preload("Tools").Preload("MCPServers").Preload("ModelRouters").Preload("SemanticRouters").Preload("Tags").Find(a).Error
	return totalCount, totalPages, err
}

// ListByUserID returns all apps a specific user owns (UserOwnedApps) with
// pagination
func (a *Apps) ListByUserID(db *gorm.DB, userID uint, pageSize int, pageNumber int, all bool, sort string) (int64, int, error) {
	var totalCount int64
	query := db.Model(&App{}).Scopes(UserOwnedApps(userID))

	order, err := AppSortOrder(sort)
	if err != nil {
		return 0, 0, err
	}
	query = query.Order(order)

	if err := query.Count(&totalCount).Error; err != nil {
		return 0, 0, err
	}

	totalPages := 1 // Always at least 1 page, even with no results
	if !all && totalCount > 0 {
		totalPages = int(totalCount) / pageSize
		if int(totalCount)%pageSize != 0 {
			totalPages++
		}
	}

	if !all {
		offset := (pageNumber - 1) * pageSize
		query = query.Offset(offset).Limit(pageSize)
	}

	err = query.Preload("Credential").Preload("Datasources").Preload("LLMs").Preload("Tools").Preload("MCPServers").Preload("ModelRouters").Preload("SemanticRouters").Preload("Tags").Find(a).Error
	return totalCount, totalPages, err
}

// Search returns apps matching the given search term with pagination
// Searches across app name, description, and associated user's name and email
func (a *Apps) Search(db *gorm.DB, searchTerm string, pageSize int, pageNumber int, all bool, sort string) (int64, int, error) {
	var totalCount int64
	searchPattern := "%" + searchTerm + "%"
	// Join with users table to search by user name/email as well
	query := db.Model(&App{}).
		Joins("LEFT JOIN users ON users.id = apps.user_id").
		Where("apps.name LIKE ? OR apps.description LIKE ? OR users.name LIKE ? OR users.email LIKE ?",
			searchPattern, searchPattern, searchPattern, searchPattern)

	order, err := AppSortOrder(sort)
	if err != nil {
		return 0, 0, err
	}
	query = query.Order(order)

	if err := query.Count(&totalCount).Error; err != nil {
		return 0, 0, err
	}

	totalPages := 1
	if !all {
		totalPages = int(totalCount) / pageSize
		if int(totalCount)%pageSize != 0 {
			totalPages++
		}
	}

	if !all {
		offset := (pageNumber - 1) * pageSize
		query = query.Offset(offset).Limit(pageSize)
	}

	err = query.Preload("Credential").Preload("Datasources").Preload("LLMs").Preload("Tools").Preload("MCPServers").Preload("ModelRouters").Preload("SemanticRouters").Preload("Tags").Find(a).Error
	return totalCount, totalPages, err
}

// GetByTag retrieves all apps with a specific tag
func (a *Apps) GetByTag(db *gorm.DB, tagName string) error {
	return db.Preload("Credential").Preload("Datasources").Preload("LLMs").Preload("Tools").Preload("MCPServers").Preload("ModelRouters").Preload("SemanticRouters").Preload("Tags").
		Joins("JOIN app_tags ON app_tags.app_id = apps.id").
		Joins("JOIN tags ON tags.id = app_tags.tag_id").
		Where("tags.name = ?", tagName).
		Find(a).Error
}

// Count returns the total number of apps
func (a *App) Count(db *gorm.DB) (int64, error) {
	var count int64
	err := db.Model(&App{}).Count(&count).Error
	return count, err
}

// CountByUserID returns the number of apps a specific user owns
// (UserOwnedApps)
func (a *App) CountByUserID(db *gorm.DB, userID uint) (int64, error) {
	var count int64
	err := db.Model(&App{}).Scopes(UserOwnedApps(userID)).Count(&count).Error
	return count, err
}

func (a *Apps) GetAppCount(db *gorm.DB) (int64, error) {
	var count int64
	err := db.Model(&App{}).Count(&count).Error

	return count, err
}
