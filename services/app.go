package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

var ERRPrivacyScoreMismatch = errors.New("Datasources have higher privacy requirements than the selected LLMs")

// CreateApp creates a new app with validity checks
func (s *Service) CreateApp(name, description string, userID uint, datasourceIDs []uint, llmIDs []uint, toolIDs []uint, monthlyBudget *float64, budgetStartDate *time.Time, metadata map[string]interface{}, opts ...AppOption) (*models.App, error) {
	// toolIDs is already of type []uint, no conversion needed
	o := resolveAppOptions(opts)

	// Check if datasources have higher privacy score than LLMs (and the
	// routers the App is granted, which count as providers)
	routerProviders, err := s.routerProvidersFor(o, nil)
	if err != nil {
		return nil, err
	}
	if err := s.validatePrivacyScoresWithPluginResources(datasourceIDs, llmIDs, toolIDs, nil, routerProviders...); err != nil {
		return nil, err
	}
	// A chat-only tool has no endpoint an App credential could unlock.
	if err := s.rejectChatOnlyTools(nil, toolIDs); err != nil {
		return nil, err
	}

	// A nil budget is "none requested": the team's default allocation, or
	// DEFAULT_APP_BUDGET, or no limit. 0 is a budget of zero.
	app := &models.App{
		Name:            name,
		Description:     description,
		UserID:          userID,
		MonthlyBudget:   monthlyBudget,
		BudgetStartDate: budgetStartDate,
		Namespace:       "", // Default to global namespace
		Metadata:        keepGovernanceFlags(metadata, nil),
		ExternalRef:     o.externalRef,
	}
	if o.memberProjectID != nil {
		// A member App is pinned to its project for good, from its insert.
		pid := *o.memberProjectID
		app.ProjectID = &pid
		app.ManagedByProject = true
	}

	if err := applyNewAgent(app, o); err != nil {
		return nil, err
	}
	// The requested period goes first, so the team attribution sees it.
	if err := applyAppBudgetPeriod(app, o); err != nil {
		return nil, err
	}

	// Attribute the App to its team; a managed team pool supplies (or
	// validates) its budget.
	fromTeam, err := s.attributeNewApp(app, o)
	if err != nil {
		return nil, err
	}
	if err := applyAppTracing(app, o); err != nil {
		return nil, err
	}

	// Apply default budget if not set and default is configured
	defaultBudget := config.Get("").DefaultAppBudget
	if !fromTeam && !app.ManagedByProject && app.MonthlyBudget == nil && defaultBudget != nil && *defaultBudget > 0 {
		app.MonthlyBudget = defaultBudget
		if app.BudgetStartDate == nil {
			now := time.Now()
			app.BudgetStartDate = &now
		}
	}

	if err := s.EntitlementsService().GuardAppCreate(s.DB, userID, o.selfService, func(tx *gorm.DB) error {
		// One transaction: a refused App leaves no credential behind.
		return tx.Transaction(func(tx *gorm.DB) error { return app.Create(tx) })
	}); err != nil {
		return nil, err
	}
	if o.created != nil {
		o.created.id = app.ID
	}
	s.auditNewSubjectAssertion(app, o.agent)

	if err := setAppRouterGrants(s.DB, app, o, true); err != nil {
		return nil, err
	}

	// Add datasources to the app
	for _, dsID := range datasourceIDs {
		ds, err := s.GetDatasourceByID(dsID)
		if err != nil {
			return nil, err
		}
		if err := app.AddDatasource(s.DB, ds); err != nil {
			return nil, err
		}
	}

	// Add LLMs to the app
	for _, llmID := range llmIDs {
		llm, err := s.GetLLMByID(llmID)
		if err != nil {
			return nil, err
		}
		if err := app.AddLLM(s.DB, llm); err != nil {
			return nil, err
		}
	}

	// Add Tools to the app
	for _, toolID := range toolIDs {
		tool, err := s.GetToolByID(toolID) // Assuming GetToolByID exists
		if err != nil {
			return nil, fmt.Errorf("failed to get tool %d: %w", toolID, err)
		}
		if err := app.AddTool(s.DB, tool); err != nil {
			return nil, fmt.Errorf("failed to add tool %d to app: %w", toolID, err)
		}
	}

	// Get the user who created the app
	// A member App is made by its project, not asked for: no admin notice.
	user, err := s.GetUserByID(userID)
	if app.ManagedByProject {
		// nothing to tell
	} else if err != nil {
		// Log error but don't fail app creation
		fmt.Printf("Error getting user for notification: %v\n", err)
	} else {
		// Send notification to admin users
		data := struct {
			AppName        string
			AppDescription string
			UserName       string
			AppDetailsURL  string
		}{
			AppName:        app.Name,
			AppDescription: app.Description,
			UserName:       user.Name,
			AppDetailsURL:  fmt.Sprintf("/admin/apps/%d", app.ID),
		}
		notificationID := fmt.Sprintf("new_app_%d_%d", app.ID, time.Now().UnixNano())
		// The owner is the actor: an administrator creating their own app is
		// not told about it, and the in-app record is a one-line summary that
		// links to the app rather than the email body.
		if err := s.NotificationService.NotifyTemplate(notificationID, "New App Created on AI Portal", "admin-app-notification.tmpl", data, models.NotifyAdmins, NotifyOptions{
			Type:    "app",
			Link:    fmt.Sprintf("/admin/apps/%d", app.ID),
			ActorID: userID,
			Summary: fmt.Sprintf("%s created the app \"%s\".", user.Name, app.Name),
		}); err != nil {
			// Ignore notification errors - they shouldn't fail app creation
			fmt.Printf("Error sending admin notification: %v\n", err)
		}
	}
	// Reload app to get all associations
	// err = app.Get(s.DB, app.ID)
	// if err != nil {
	// 	return nil, fmt.Errorf("failed to reload app: %w", err)
	// }
	// return app, nil

	// Fetch into a new instance before returning to ensure all associations are freshly loaded
	finalApp := &models.App{}
	if err := finalApp.Get(s.DB, app.ID); err != nil {
		return nil, fmt.Errorf("failed to fetch final app state for app ID %d: %w", app.ID, err)
	}

	// Emit system event
	if s.SystemEvents != nil {
		s.SystemEvents.EmitAppCreated(finalApp, finalApp.ID, userID)
	}
	if o.created != nil {
		o.created.announced = true
	}

	return finalApp, nil
}

// CreateAppWithNamespace creates a new app with namespace support
func (s *Service) CreateAppWithNamespace(name, description string, userID uint, datasourceIDs []uint, llmIDs []uint, toolIDs []uint, monthlyBudget *float64, budgetStartDate *time.Time, namespace string, metadata map[string]interface{}, opts ...AppOption) (*models.App, error) {
	// toolIDs is already of type []uint, no conversion needed
	o := resolveAppOptions(opts)

	// Check if datasources have higher privacy score than LLMs (and the
	// routers the App is granted, which count as providers)
	routerProviders, err := s.routerProvidersFor(o, nil)
	if err != nil {
		return nil, err
	}
	if err := s.validatePrivacyScoresWithPluginResources(datasourceIDs, llmIDs, toolIDs, nil, routerProviders...); err != nil {
		return nil, err
	}
	// A chat-only tool has no endpoint an App credential could unlock.
	if err := s.rejectChatOnlyTools(nil, toolIDs); err != nil {
		return nil, err
	}

	// A nil budget is "none requested": the team's default allocation, or
	// DEFAULT_APP_BUDGET, or no limit. 0 is a budget of zero.
	app := &models.App{
		Name:            name,
		Description:     description,
		UserID:          userID,
		MonthlyBudget:   monthlyBudget,
		BudgetStartDate: budgetStartDate,
		Namespace:       namespace,
		Metadata:        keepGovernanceFlags(metadata, nil),
		ExternalRef:     o.externalRef,
	}

	if err := applyNewAgent(app, o); err != nil {
		return nil, err
	}
	// The requested period goes first, so the team attribution sees it.
	if err := applyAppBudgetPeriod(app, o); err != nil {
		return nil, err
	}

	// Attribute the App to its team; a managed team pool supplies (or
	// validates) its budget.
	fromTeam, err := s.attributeNewApp(app, o)
	if err != nil {
		return nil, err
	}
	if err := applyAppTracing(app, o); err != nil {
		return nil, err
	}

	// Apply default budget if not set and default is configured
	defaultBudget := config.Get("").DefaultAppBudget
	if !fromTeam && app.MonthlyBudget == nil && defaultBudget != nil && *defaultBudget > 0 {
		app.MonthlyBudget = defaultBudget
		if app.BudgetStartDate == nil {
			now := time.Now()
			app.BudgetStartDate = &now
		}
	}

	if err := s.EntitlementsService().GuardAppCreate(s.DB, userID, o.selfService, func(tx *gorm.DB) error { return app.Create(tx) }); err != nil {
		return nil, err
	}
	s.auditNewSubjectAssertion(app, o.agent)

	if err := setAppRouterGrants(s.DB, app, o, true); err != nil {
		return nil, err
	}

	// Add datasources to the app
	for _, dsID := range datasourceIDs {
		ds, err := s.GetDatasourceByID(dsID)
		if err != nil {
			return nil, err
		}
		if err := app.AddDatasource(s.DB, ds); err != nil {
			return nil, err
		}
	}

	// Add LLMs to the app
	for _, llmID := range llmIDs {
		llm, err := s.GetLLMByID(llmID)
		if err != nil {
			return nil, err
		}
		if err := app.AddLLM(s.DB, llm); err != nil {
			return nil, err
		}
	}

	// Add Tools to the app
	for _, toolID := range toolIDs {
		tool, err := s.GetToolByID(toolID)
		if err != nil {
			return nil, fmt.Errorf("failed to get tool %d: %w", toolID, err)
		}
		if err := app.AddTool(s.DB, tool); err != nil {
			return nil, fmt.Errorf("failed to add tool %d to app: %w", toolID, err)
		}
	}

	// Fetch into a new instance before returning to ensure all associations are freshly loaded
	finalApp := &models.App{}
	if err := finalApp.Get(s.DB, app.ID); err != nil {
		return nil, fmt.Errorf("failed to fetch final app state for app ID %d: %w", app.ID, err)
	}

	// Emit system event
	if s.SystemEvents != nil {
		s.SystemEvents.EmitAppCreated(finalApp, finalApp.ID, userID)
	}

	return finalApp, nil
}

// UpdateApp updates an existing app with validity checks.
//
// UpdateApp does not change an App's namespace. If that is ever added, the
// change must raise credential.changed for the App's key
// (s.appCredentialChanged): edges of the old namespace may hold a cached
// "valid" answer for it.
func (s *Service) UpdateApp(id uint, name, description string, userID uint, datasourceIDs []uint, llmIDs []uint, toolIDs []uint, monthlyBudget *float64, budgetStartDate *time.Time, metadata map[string]interface{}, opts ...AppOption) (*models.App, error) {
	app, err := s.GetAppByID(id)
	if err != nil {
		return nil, err
	}
	o := resolveAppOptions(opts)
	if err := refuseMemberAppUpdate(app, name, userID, datasourceIDs, llmIDs, toolIDs, monthlyBudget, budgetStartDate, o); err != nil {
		return nil, err
	}
	fromProjects := o.projectHost // before the guard's result is recorded in it
	if app.ManagedByProject {
		// What changes passed the guard: the asset calls below may proceed.
		o.projectHost = true
	}
	if err := applyAgentUpdate(app, o); err != nil {
		return nil, err
	}

	// toolIDs is already of type []uint, no conversion needed

	// Check if datasources have higher privacy score than LLMs (and the
	// routers the App is granted, which count as providers)
	routerProviders, err := s.routerProvidersFor(o, app)
	if err != nil {
		return nil, err
	}
	if err := s.validatePrivacyScoresWithPluginResources(datasourceIDs, llmIDs, toolIDs, nil, routerProviders...); err != nil {
		return nil, err
	}
	// New bindings to a chat-only tool are refused; ones the App already has
	// are kept (see rejectChatOnlyTools).
	if err := s.rejectChatOnlyTools(&app.ID, toolIDs); err != nil {
		return nil, err
	}

	// A budget change, or a move to another team, must fit the destination
	// team's pool.
	if o.teamID != nil {
		if err := s.validateAppTeam(*o.teamID); err != nil {
			return nil, err
		}
	}
	if s.TeamBudget != nil {
		if err := s.TeamBudget.ValidateAllocation(app, monthlyBudget, o.teamID); err != nil {
			return nil, teamBudgetError(err, fromProjects)
		}
	}
	if o.teamID != nil && (app.TeamID == nil || *app.TeamID != *o.teamID) {
		app.TeamID = o.teamID
	}
	if err := applyAppTracing(app, o); err != nil {
		return nil, err
	}
	if err := applyAppBudgetPeriod(app, o); err != nil {
		return nil, err
	}
	// A pin change is checked before anything is written and written
	// after the App (models.SetAppProject: an ordinary update leaves
	// project_id alone).
	repin, err := s.checkAppProjectChange(app, o)
	if err != nil {
		return nil, err
	}

	app.Name = name
	app.Description = description
	app.UserID = userID
	app.MonthlyBudget = monthlyBudget
	app.BudgetStartDate = budgetStartDate
	app.Metadata = keepGovernanceFlags(metadata, app.Metadata)
	if o.externalRef.ExternalID != "" {
		app.ExternalID = o.externalRef.ExternalID
	}
	if o.externalRef.ManagedBy != "" {
		app.ManagedBy = o.externalRef.ManagedBy
	}

	// A change to the datasources or tools by anyone but a full
	// administrator clears the attested guardrail capability.
	reset, err := s.guardCapabilityDrift(app.ID, o, func(tx *gorm.DB) error {
		// Update datasources
		if err := updateAppDatasources(tx, app, datasourceIDs); err != nil {
			return err
		}

		// Update LLMs
		if err := updateAppLLMs(tx, app, llmIDs); err != nil {
			return err
		}

		// Update Tools
		if err := updateAppTools(tx, app, toolIDs); err != nil {
			return fmt.Errorf("failed to update app tools: %w", err)
		}

		// Update router grants, when the change sets them
		if err := setAppRouterGrants(tx, app, o, false); err != nil {
			return err
		}

		if err := updateAppKeepingFlags(tx, app); err != nil {
			return err
		}
		if repin {
			return models.SetAppProject(tx, app.ID, o.projectID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// The edit above is already saved when this fails.
	if err := s.saveSubjectAssertion(app, o.agent); err != nil {
		return nil, err
	}
	// Reload app to get all associations
	err = app.Get(s.DB, app.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to reload app: %w", err)
	}
	app.GuardrailCapabilityReset = reset

	// Emit system event
	if s.SystemEvents != nil {
		s.SystemEvents.EmitAppUpdated(app, app.ID, userID)
	}

	return app, nil
}

// PatchAppMetadata atomically updates a single metadata key on an app.
// If deleteKey is true, the key is removed. Otherwise, the value (JSON string) is set.
// Uses a database transaction for safe concurrent access. PostgreSQL uses FOR UPDATE
// row locking; SQLite serializes transactions implicitly.
func (s *Service) PatchAppMetadata(appID uint, key, value string, deleteKey bool) (map[string]interface{}, error) {
	if key == AppGovernanceFlagsKey {
		return nil, ErrReservedAppMetadataKey
	}
	var resultMetadata map[string]interface{}

	err := s.DB.Transaction(func(tx *gorm.DB) error {
		var app models.App
		query := tx
		// Use FOR UPDATE row locking on PostgreSQL; skip on SQLite (not supported)
		if s.DB.Dialector.Name() == "postgres" {
			query = query.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := query.First(&app, appID).Error; err != nil {
			return err
		}

		if app.Metadata == nil {
			app.Metadata = make(map[string]interface{})
		}

		if deleteKey {
			delete(app.Metadata, key)
		} else {
			// Parse the JSON value to store typed data
			var parsed interface{}
			if err := json.Unmarshal([]byte(value), &parsed); err != nil {
				// If not valid JSON, store as plain string
				app.Metadata[key] = value
			} else {
				app.Metadata[key] = parsed
			}
		}

		// Use Save to properly trigger GORM's JSON serializer for the metadata field
		if err := tx.Omit(models.AppGuardedColumns...).Save(&app).Error; err != nil {
			return err
		}

		resultMetadata = app.Metadata
		return nil
	})

	return resultMetadata, err
}

// Helper function to convert string IDs to uint IDs
func (s *Service) convertIDs(idStrings []string) ([]uint, error) {
	if idStrings == nil {
		return []uint{}, nil // Return empty slice if input is nil
	}
	ids := make([]uint, len(idStrings))
	for i, idStr := range idStrings {
		id, err := strconv.ParseUint(idStr, 10, 32)
		if err != nil {
			return nil, err
		}
		ids[i] = uint(id)
	}
	return ids, nil
}

// PrivacyScoreMismatch describes exactly which resource was refused and why.
//
// The bare sentinel produced "Failed to create app. Please try again." at the
// portal, which is the least useful thing it could have said: nothing about the
// request has changed, so retrying can never succeed. Carry the offending pair
// and the two numbers so the caller can name them.
//
// It unwraps to ERRPrivacyScoreMismatch, so existing errors.Is checks still
// classify it as a privacy refusal.
type PrivacyScoreMismatch struct {
	ResourceKind  string // "Data source", "Tool", "Plugin resource"
	ResourceName  string
	ResourceScore int
	LLMName       string
	MaxLLMScore   int // -1 when the app carries no providers at all
}

func (e *PrivacyScoreMismatch) Error() string {
	subject := e.ResourceKind
	if e.ResourceName != "" {
		subject = fmt.Sprintf("%s %q", e.ResourceKind, e.ResourceName)
	}

	if e.MaxLLMScore < 0 {
		return fmt.Sprintf(
			"%s requires privacy level %d, but this app has no LLM providers to compare against. Add a provider with a privacy level of at least %d.",
			subject, e.ResourceScore, e.ResourceScore,
		)
	}

	provider := "the highest-privacy provider on this app"
	if e.LLMName != "" {
		provider = fmt.Sprintf("the highest-privacy provider on this app (%q)", e.LLMName)
	}

	return fmt.Sprintf(
		"%s requires privacy level %d, but %s is at %d. Select a provider with a privacy level of at least %d, or remove the %s.",
		subject, e.ResourceScore, provider, e.MaxLLMScore, e.ResourceScore,
		strings.ToLower(e.ResourceKind),
	)
}

func (e *PrivacyScoreMismatch) Unwrap() error { return ERRPrivacyScoreMismatch }

// validatePrivacyScores checks that no attached resource requires a higher
// privacy level than the app's providers can offer.
func (s *Service) validatePrivacyScores(datasourceIDs, llmIDs, toolIDs []uint) error {
	return s.validatePrivacyScoresWithPluginResources(datasourceIDs, llmIDs, toolIDs, nil)
}

// validatePrivacyScoresWithPluginResources extends privacy validation to include
// plugin resource scores. The generalized rule: no resource score (datasource,
// tool or plugin resource) may exceed the max LLM privacy score in the app.
//
// Tools were previously exempt, so a privacy-80 tool paired with a privacy-0
// provider was accepted and a credential minted, while the same user pairing
// that provider with a privacy-80 datasource was refused. The mismatch then
// surfaced at chat time, where it does not skip the offending tool -- it fails
// the entire chat session, presenting as a composer that never enables.
//
// providers are further providers beside the LLMs: the App's Model Routers,
// each scored by the least private LLM it can reach.
func (s *Service) validatePrivacyScoresWithPluginResources(datasourceIDs, llmIDs, toolIDs []uint, pluginResourceScores []int, providers ...privacyResource) error {
	// Loaded in bulk: one query per resource kind rather than one per id.
	// See privacy_score_lookup.go for the behaviours this preserves.
	llms, err := s.loadLLMPrivacyScores(llmIDs)
	if err != nil {
		return err
	}

	var maxLLMScore int = -1 // Default to -1 if no LLMs
	var maxLLMName string
	for _, llmID := range llmIDs {
		llm := llms[llmID]
		if llm.Score > maxLLMScore {
			maxLLMScore = llm.Score
			maxLLMName = llm.Name
		}
	}
	for _, p := range providers {
		if p.Score > maxLLMScore {
			maxLLMScore = p.Score
			maxLLMName = p.Name
		}
	}

	datasources, err := s.loadDatasourcePrivacyScores(datasourceIDs)
	if err != nil {
		return err
	}

	// Iterated in the order the caller supplied, so a refusal names the same
	// resource it always did.
	for _, dsID := range datasourceIDs {
		ds := datasources[dsID]
		if ds.Score > maxLLMScore {
			return &PrivacyScoreMismatch{
				ResourceKind:  "Data source",
				ResourceName:  ds.Name,
				ResourceScore: ds.Score,
				LLMName:       maxLLMName,
				MaxLLMScore:   maxLLMScore,
			}
		}
	}

	// Tools are only compared once the app actually has a provider. An app with
	// tools and no providers cannot invoke them -- there is nothing to leak to --
	// and refusing here would newly break "create the app, add a provider later".
	// Adding a provider re-runs this check with both sides present.
	//
	// Note this is deliberately more lenient than the datasource rule above,
	// which has always refused when the app carries no providers (score > -1).
	// Which of the two is right is a product decision; see #503.
	//
	// The tool query is skipped entirely when there is no provider to compare
	// against, so the lenient path costs nothing.
	if maxLLMScore >= 0 && len(toolIDs) > 0 {
		tools, err := s.loadToolPrivacyScores(toolIDs)
		if err != nil {
			return err
		}

		for _, toolID := range toolIDs {
			tool := tools[toolID]
			if tool.Score > maxLLMScore {
				return &PrivacyScoreMismatch{
					ResourceKind:  "Tool",
					ResourceName:  tool.Name,
					ResourceScore: tool.Score,
					LLMName:       maxLLMName,
					MaxLLMScore:   maxLLMScore,
				}
			}
		}
	}

	// Check plugin resource scores against max LLM score
	for _, score := range pluginResourceScores {
		if score > maxLLMScore {
			return &PrivacyScoreMismatch{
				ResourceKind:  "Plugin resource",
				ResourceScore: score,
				LLMName:       maxLLMName,
				MaxLLMScore:   maxLLMScore,
			}
		}
	}

	return nil
}

// updateAppDatasources updates the datasources associated with an app
func updateAppDatasources(db *gorm.DB, app *models.App, datasourceIDs []uint) error {
	// Load existing datasources
	db.Model(app).Association("Datasources").Find(&app.Datasources)

	// Remove all existing datasources
	for _, ds := range app.Datasources {
		if err := app.RemoveDatasource(db, &ds); err != nil {
			return err
		}
	}

	// Add all new datasources, by id: saving one locks its secret_references
	// rows until the commit, so every edit takes them in the same order
	for _, dsID := range slices.Sorted(slices.Values(datasourceIDs)) {
		ds := models.NewDatasource()
		if err := ds.Get(db, dsID); err != nil {
			return err
		}
		if err := app.AddDatasource(db, ds); err != nil {
			return err
		}
	}

	return nil
}

// updateAppLLMs updates the LLMs associated with an app
func updateAppLLMs(db *gorm.DB, app *models.App, llmIDs []uint) error {
	// Load existing LLMs
	db.Model(app).Association("LLMs").Find(&app.LLMs)

	// Remove all existing LLMs
	for _, llm := range app.LLMs {
		if err := app.RemoveLLM(db, &llm); err != nil {
			return err
		}
	}

	// Add all new LLMs, by id: saving one locks its secret_references
	// rows until the commit, so every edit takes them in the same order
	for _, llmID := range slices.Sorted(slices.Values(llmIDs)) {
		llm := models.NewLLM()
		if err := llm.Get(db, llmID); err != nil {
			return err
		}
		if err := app.AddLLM(db, llm); err != nil {
			return err
		}
	}

	return nil
}

// updateAppTools updates the Tools associated with an app
func updateAppTools(db *gorm.DB, app *models.App, toolIDs []uint) error {
	// Load existing Tools
	db.Model(app).Association("Tools").Find(&app.Tools)

	// Remove all existing Tools
	for _, tool := range app.Tools {
		if err := app.RemoveTool(db, &tool); err != nil {
			return err
		}
	}

	// Add all new Tools, by id: saving one locks its secret_references
	// rows until the commit, so every edit takes them in the same order
	for _, toolID := range slices.Sorted(slices.Values(toolIDs)) {
		tool := models.NewTool()
		if err := tool.Get(db, toolID); err != nil {
			return err
		}
		if err := app.AddTool(db, tool); err != nil {
			return err
		}
	}

	return nil
}

// GetAppByID retrieves an app by its ID
func (s *Service) GetAppByID(id uint) (*models.App, error) {
	app := models.NewApp()
	if err := app.Get(s.DB, id); err != nil {
		return nil, err
	}
	return app, nil
}

// GetAppByCredentialID retrieves an app by its credential ID
func (s *Service) GetAppByCredentialID(credentialID uint) (*models.App, error) {
	app := models.NewApp()
	if err := app.GetByCredentialID(s.DB, credentialID); err != nil {
		return nil, err
	}
	return app, nil
}

// DeleteApp deletes an app
func (s *Service) DeleteApp(id uint) error {
	return s.DeleteAppIn(context.Background(), id)
}

// DeleteAppIn is DeleteApp for a change of several Apps: the wait for Tyk is
// left to the SyncMCPGrantsOnce that ctx comes from.
func (s *Service) DeleteAppIn(ctx context.Context, id uint) error {
	return s.deleteApp(ctx, id, true, false)
}

// DeleteAppNoEvent is DeleteApp for a caller that emits system.app.deleted
// itself (the by-external-id route, which adds the external_id).
func (s *Service) DeleteAppNoEvent(id uint) error {
	return s.deleteApp(context.Background(), id, false, false)
}

// AppIsTemplateError refuses deleting an App that token authentication
// template mappings clone (auto-provisioning): the mappings must be
// changed or removed first.
type AppIsTemplateError struct {
	PermissionTags []string
}

func (e *AppIsTemplateError) Error() string {
	return fmt.Sprintf("the App is the template of the token authentication template mappings for %s; change or remove them first",
		strings.Join(e.PermissionTags, ", "))
}

// refuseAppDeletion refuses deleting a member App outside its project
// (projectHost; a half-made one on join): the membership is what gets
// removed. It refuses a template of token authentication mappings too.
func refuseAppDeletion(db *gorm.DB, app *models.App, projectHost bool) error {
	if app.ManagedByProject && !projectHost {
		return projects.ErrManagedByProject.WithMessage("this App is managed by its project: remove the member from the project instead of deleting the App")
	}
	var tags []string
	if err := db.Model(&models.TokenAuthTemplateMapping{}).Where("template_app_id = ?", app.ID).
		Order("permission_tag").Pluck("permission_tag", &tags).Error; err != nil {
		return err
	}
	if len(tags) > 0 {
		return &AppIsTemplateError{PermissionTags: tags}
	}
	return nil
}

// clearAppGrants removes what the App was granted, for its deletion.
func clearAppGrants(tx *gorm.DB, app *models.App) error {
	for _, grants := range []string{"Datasources", "LLMs", "Tools", "ModelRouters", "SemanticRouters", "MCPServers"} {
		if err := tx.Model(&models.App{ID: app.ID}).Association(grants).Clear(); err != nil {
			return fmt.Errorf("failed to clear the App's %s: %w", grants, err)
		}
	}
	if err := models.DeleteAppPluginResources(tx, app.ID); err != nil {
		return fmt.Errorf("failed to clear app plugin resources: %w", err)
	}
	return nil
}

// deleteApp removes an App. A member App is removed only by its project
// (projectHost; a half-made one on join): anyone else is refused, the
// membership is what gets removed.
func (s *Service) deleteApp(ctx context.Context, id uint, emit, projectHost bool) error {
	_, err := s.deleteAppIf(ctx, id, emit, projectHost, nil)
	return err
}

// deleteAppIf is deleteApp if decide, when given, returns no error. decide sees
// the App as lockApp reads it, with its row locked. The decision, the refusals
// and the deletion of the App with its key, grants and identity bindings are
// one transaction: a refusal or a failure leaves everything as it was, and
// nothing can switch the App or its key on in between. Events, the end of its
// MCP OAuth tokens and the Tyk MCP integration follow the commit; deleted is
// true from then on, also with an error.
func (s *Service) deleteAppIf(ctx context.Context, id uint, emit, projectHost bool,
	decide func(tx *gorm.DB, app *models.App) error) (deleted bool, err error) {
	var app *models.App
	var key *eventbridge.CredentialChanged
	if err := s.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		if app, err = lockApp(tx, id); err != nil {
			return err
		}
		if decide != nil {
			if err := decide(tx, app); err != nil {
				return err
			}
		}
		if err := refuseAppDeletion(tx, app, projectHost); err != nil {
			return err
		}
		if app.CredentialID != 0 {
			if key, err = deleteCredentialRow(tx, app.CredentialID); err != nil {
				return err
			}
		}
		if err := clearAppGrants(tx, app); err != nil {
			return err
		}
		if err := models.MarkAppGuardrails(tx, id); err != nil {
			return err
		}
		return app.Delete(tx)
	}); err != nil {
		return false, err
	}

	defer s.syncAppMCPGrantsIn(ctx, id)
	if key != nil {
		s.publishCredentialChanged(*key)
	}
	if emit && s.SystemEvents != nil {
		s.SystemEvents.EmitAppDeletedOfKind(id, 0, app.Kind, "")
	}
	// The tokens are the App's, also without a key (midsommar-clean-vhgj.186).
	if app.CredentialID != 0 {
		return true, s.revokeCredentialOAuthGrants(app.CredentialID)
	}
	return true, s.revokeAppOAuthGrants(id)
}

// GetAppsByUserID retrieves all apps for a specific user
func (s *Service) GetAppsByUserID(userID uint, scopes ...func(*gorm.DB) *gorm.DB) ([]models.App, error) {
	app := models.NewApp()
	return app.GetByUserID(s.DB.Scopes(scopes...), userID)
}

// GetAppByName retrieves an app by its name
// scopes narrow the lookup (the API's Workspace scope).
func (s *Service) GetAppByName(name string, scopes ...func(*gorm.DB) *gorm.DB) (*models.App, error) {
	app := models.NewApp()
	if err := app.GetByName(s.DB.Scopes(scopes...), name); err != nil {
		return nil, err
	}
	return app, nil
}

// ActivateAppCredential activates the credential associated with an app.
// A member App's key follows its membership: refused
// (projects.ErrManagedByProject) outside the projects service. The key of
// an agent that is not active stays off (ErrAgentSuspended,
// models.ErrAgentRevoked).
//
// It approves no agent: the key of one that awaits approval stays off
// (ErrAgentKeyNeedsPublish). A caller that may approve agents uses
// ActivateAppCredentialFor.
func (s *Service) ActivateAppCredential(appID uint) error {
	return s.ActivateAppCredentialFor(appID, nil)
}

// ActivateAppCredentialFor is ActivateAppCredential for a caller that may
// approve the agents mayApprove allows (else ErrAgentKeyNeedsPublish).
func (s *Service) ActivateAppCredentialFor(appID uint, mayApprove AgentApprover) error {
	return s.activateAppCredential(context.Background(), appID, false, mayApprove)
}

func (s *Service) activateAppCredential(ctx context.Context, appID uint, projectHost bool, mayApprove AgentApprover) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}
	if app.ManagedByProject && !projectHost {
		return errMemberAppKey
	}
	pinErr := s.requireAppProject(app)
	err = s.changeAppKey(appID, func(tx *gorm.DB, app *models.App, key *models.Credential) (*appKeyState, error) {
		if key == nil {
			return nil, errNoAppCredential
		}
		if err := refuseInactiveAgentKey(app); err != nil {
			return nil, err
		}
		if err := refuseUnapprovedAgentKey(tx, app, key, mayApprove); err != nil {
			return nil, err
		}
		// Approving an unpinned ordinary App needs its pin first while
		// require_project is on.
		if pinErr != nil {
			return nil, pinErr
		}
		return switchedByHand(key, true), nil
	})
	if err != nil {
		return err
	}
	defer s.syncAppMCPGrantsIn(ctx, appID)
	return s.appActivated(appID)
}

// switchedByHand is the state of a key switched on or off by hand: it is no
// longer off for the agent's suspension, so resuming the agent does not
// switch it back on. Any other reason stays.
func switchedByHand(key *models.Credential, active bool) *appKeyState {
	next := &appKeyState{active: active, reason: key.SuspendedReason}
	if next.reason == models.CredentialSuspendedAgent {
		next.reason = ""
	}
	return next
}

// appActivated follows switching an App's key on: afterAppKeyChange and the
// App approved event.
func (s *Service) appActivated(appID uint) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}
	if err := s.afterAppKeyChange(app, false); err != nil {
		return err
	}
	if s.SystemEvents != nil {
		s.SystemEvents.EmitAppApproved(app, app.ID, 0)
	}
	return nil
}

// DeactivateAppCredential deactivates the credential associated with an
// app. A member App's key follows its membership: refused
// (projects.ErrManagedByProject) outside the projects service.
func (s *Service) DeactivateAppCredential(appID uint) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}
	if app.ManagedByProject {
		return errMemberAppKey
	}
	err = s.changeAppKey(appID, func(_ *gorm.DB, _ *models.App, key *models.Credential) (*appKeyState, error) {
		if key == nil {
			return nil, errNoAppCredential
		}
		return switchedByHand(key, false), nil
	})
	if err != nil {
		return err
	}
	defer s.syncAppMCPGrants(appID)
	return s.afterAppKeyChange(app, true)
}

// ResetAppBudget resets the budget period for an app by setting the start date to today
func (s *Service) ResetAppBudget(appID uint) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}

	if app.MonthlyBudget == nil || *app.MonthlyBudget <= 0 {
		return errors.New("app does not have a budget configured")
	}

	now := time.Now()
	app.BudgetStartDate = &now

	if err := updateAppKeepingFlags(s.DB, app); err != nil {
		return err
	}

	// Clear budget cache so new calculations start fresh, here and on
	// the other replicas.
	if s.Budget != nil {
		s.Budget.ClearCache()
	}
	replicas.Signal(context.Background(), replicas.SignalBudgets)

	return nil
}

// AddDatasourceToApp adds a datasource to an app. Unless opts name a full
// administrator (WithCapabilityActor), it clears an attested guardrail
// capability.
func (s *Service) AddDatasourceToApp(appID, datasourceID uint, opts ...AppOption) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}

	datasource, err := s.GetDatasourceByID(datasourceID)
	if err != nil {
		return err
	}

	o := resolveAppOptions(opts)
	if err := s.refuseMemberAppChange(appID, o); err != nil {
		return err
	}
	_, err = s.guardCapabilityDrift(appID, o, func(tx *gorm.DB) error {
		return app.AddDatasource(tx, datasource)
	})
	return err
}

// RemoveDatasourceFromApp removes a datasource from an app. Unless opts name
// a full administrator (WithCapabilityActor), it clears an attested
// guardrail capability.
func (s *Service) RemoveDatasourceFromApp(appID, datasourceID uint, opts ...AppOption) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}

	datasource, err := s.GetDatasourceByID(datasourceID)
	if err != nil {
		return err
	}

	o := resolveAppOptions(opts)
	if err := s.refuseMemberAppChange(appID, o); err != nil {
		return err
	}
	_, err = s.guardCapabilityDrift(appID, o, func(tx *gorm.DB) error {
		return app.RemoveDatasource(tx, datasource)
	})
	return err
}

// GetAppDatasources retrieves all datasources associated with an app
func (s *Service) GetAppDatasources(appID uint) ([]models.Datasource, error) {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return nil, err
	}

	if err := app.GetDatasources(s.DB); err != nil {
		return nil, err
	}

	return app.Datasources, nil
}

// AddLLMToApp adds an LLM to an app
func (s *Service) AddLLMToApp(appID, llmID uint) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}

	llm, err := s.GetLLMByID(llmID)
	if err != nil {
		return err
	}

	if err := s.refuseMemberAppChange(appID, appOptions{}); err != nil {
		return err
	}
	return s.changeAppLLMs(appID, func(tx *gorm.DB) error { return app.AddLLM(tx, llm) })
}

// RemoveLLMFromApp removes an LLM from an app
func (s *Service) RemoveLLMFromApp(appID, llmID uint) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}

	llm, err := s.GetLLMByID(llmID)
	if err != nil {
		return err
	}

	if err := s.refuseMemberAppChange(appID, appOptions{}); err != nil {
		return err
	}
	return s.changeAppLLMs(appID, func(tx *gorm.DB) error { return app.RemoveLLM(tx, llm) })
}

// changeAppLLMs runs change, a change to the App's LLMs, in a transaction with
// the App's row locked, and moves its updated_at if they changed.
func (s *Service) changeAppLLMs(appID uint, change func(tx *gorm.DB) error) error {
	return s.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := lockApp(tx, appID); err != nil {
			return err
		}
		held := func() (ids []uint, err error) {
			err = tx.Table("app_llms").Where("app_id = ?", appID).Order("llm_id").Pluck("llm_id", &ids).Error
			return ids, err
		}
		before, err := held()
		if err != nil {
			return err
		}
		if err := change(tx); err != nil {
			return err
		}
		after, err := held()
		if err != nil || slices.Equal(before, after) {
			return err
		}
		return models.TouchApps(tx, appID)
	})
}

// GetAppLLMs retrieves all LLMs associated with an app
func (s *Service) GetAppLLMs(appID uint, pageSize int, pageNumber int, all bool) ([]models.LLM, int64, int, error) {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return nil, 0, 0, err
	}

	llms, totalCount, totalPages, err := app.GetLLMs(s.DB, pageSize, pageNumber, all)
	if err != nil {
		return nil, 0, 0, err
	}

	return llms, totalCount, totalPages, nil
}

// AddToolToApp adds a tool to an app. Unless opts name a full administrator
// (WithCapabilityActor), it clears an attested guardrail capability; the
// returned App's GuardrailCapabilityReset says so.
func (s *Service) AddToolToApp(appID, toolID uint, opts ...AppOption) (*models.App, error) {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return nil, fmt.Errorf("failed to get app %d: %w", appID, err)
	}

	tool, err := s.GetToolByID(toolID) // Assuming GetToolByID exists
	if err != nil {
		return nil, fmt.Errorf("failed to get tool %d: %w", toolID, err)
	}
	if err := s.rejectChatOnlyTools(&app.ID, []uint{toolID}); err != nil {
		return nil, err
	}

	// Check if the tool is already associated to prevent duplicates if necessary,
	// though GORM's Append usually handles this for many2many.
	// For explicit control or error messaging:
	// for _, t := range app.Tools {
	// 	if t.ID == toolID {
	// 		return app, errors.New("tool already associated with this app")
	// 	}
	// }

	o := resolveAppOptions(opts)
	if err := s.refuseMemberAppChange(appID, o); err != nil {
		return nil, err
	}
	reset, err := s.guardCapabilityDrift(appID, o, func(tx *gorm.DB) error {
		return app.AddTool(tx, tool)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to add tool %d to app %d: %w", toolID, appID, err)
	}
	// Reload app to get all associations, including the newly added tool.
	err = app.Get(s.DB, app.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to reload app %d: %w", appID, err)
	}
	app.GuardrailCapabilityReset = reset
	return app, nil
}

// RemoveToolFromApp removes a tool from an app. Unless opts name a full
// administrator (WithCapabilityActor), it clears an attested guardrail
// capability.
func (s *Service) RemoveToolFromApp(appID, toolID uint, opts ...AppOption) error {
	_, err := s.RemoveToolFromAppReportingReset(appID, toolID, opts...)
	return err
}

// RemoveToolFromAppReportingReset is RemoveToolFromApp, reporting whether it
// cleared the App's guardrail capability visibly.
func (s *Service) RemoveToolFromAppReportingReset(appID, toolID uint, opts ...AppOption) (bool, error) {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return false, fmt.Errorf("failed to get app %d: %w", appID, err)
	}

	tool, err := s.GetToolByID(toolID) // Assuming GetToolByID exists
	if err != nil {
		return false, fmt.Errorf("failed to get tool %d: %w", toolID, err)
	}

	o := resolveAppOptions(opts)
	if err := s.refuseMemberAppChange(appID, o); err != nil {
		return false, err
	}
	reset, err := s.guardCapabilityDrift(appID, o, func(tx *gorm.DB) error {
		return app.RemoveTool(tx, tool)
	})
	if err != nil {
		// Check if the error is because the association does not exist
		if errors.Is(err, gorm.ErrRecordNotFound) || err.Error() == "record not found" { // GORM might return different error types/messages
			return reset, fmt.Errorf("tool %d not associated with app %d or not found: %w", toolID, appID, err)
		}
		return reset, fmt.Errorf("failed to remove tool %d from app %d: %w", toolID, appID, err)
	}
	return reset, nil
}

// GetAppTools retrieves all tools associated with an app
func (s *Service) GetAppTools(appID uint) ([]models.Tool, error) {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return nil, fmt.Errorf("failed to get app %d: %w", appID, err)
	}

	// The GetTools method was added to models.App
	tools, err := app.GetTools(s.DB)
	if err != nil {
		return nil, fmt.Errorf("failed to get tools for app %d: %w", appID, err)
	}
	return tools, nil
}

// ListApps returns all apps
func (s *Service) ListApps() (models.Apps, error) {
	app := models.NewApp()
	return app.List(s.DB)
}

// ListAppsWithPagination returns a paginated list of apps
// scopes narrow the list (the API's Workspace scope and filter); counts and
// pages follow them.
func (s *Service) ListAppsWithPagination(pageSize, pageNumber int, all bool, sort string, scopes ...func(*gorm.DB) *gorm.DB) (models.Apps, int64, int, error) {
	var apps models.Apps
	totalCount, totalPages, err := apps.ListWithPagination(s.DB.Scopes(scopes...), pageSize, pageNumber, all, sort)
	return apps, totalCount, totalPages, err
}

// ListAppsByUserID returns all apps for a specific user with pagination
// scopes narrow the list (models.ExcludeMemberApps for the portal).
func (s *Service) ListAppsByUserID(userID uint, pageSize, pageNumber int, all bool, sort string, scopes ...func(*gorm.DB) *gorm.DB) (models.Apps, int64, int, error) {
	var apps models.Apps
	totalCount, totalPages, err := apps.ListByUserID(s.DB.Scopes(scopes...), userID, pageSize, pageNumber, all, sort)
	return apps, totalCount, totalPages, err
}

// SearchApps returns apps matching the given search term with pagination
func (s *Service) SearchApps(searchTerm string, pageSize, pageNumber int, all bool, sort string, scopes ...func(*gorm.DB) *gorm.DB) (models.Apps, int64, int, error) {
	var apps models.Apps
	totalCount, totalPages, err := apps.Search(s.DB.Scopes(scopes...), searchTerm, pageSize, pageNumber, all, sort)
	return apps, totalCount, totalPages, err
}

// ListAppsWithFilters returns a paginated list of apps with namespace and active status filtering
func (s *Service) ListAppsWithFilters(pageSize, pageNumber int, all bool, sort, namespace string, isActive *bool, userID ...uint) (models.Apps, int64, int, error) {
	var apps models.Apps
	var userIDPtr *uint
	if len(userID) > 0 && userID[0] > 0 {
		userIDPtr = &userID[0]
	}
	totalCount, totalPages, err := apps.ListWithFilters(s.DB, pageSize, pageNumber, all, sort, namespace, isActive, userIDPtr)
	return apps, totalCount, totalPages, err
}

// CountApps returns the total number of apps
func (s *Service) CountApps(scopes ...func(*gorm.DB) *gorm.DB) (int64, error) {
	app := models.NewApp()
	return app.Count(s.DB.Scopes(scopes...))
}

// CountAppsByUserID returns the total number of apps for a specific user
func (s *Service) CountAppsByUserID(userID uint, scopes ...func(*gorm.DB) *gorm.DB) (int64, error) {
	app := models.NewApp()
	return app.CountByUserID(s.DB.Scopes(scopes...), userID)
}

// GetAppsInNamespace returns apps in a specific namespace (including global)
func (s *Service) GetAppsInNamespace(namespace string) ([]models.App, error) {
	var apps []models.App
	
	query := s.DB.Preload("Credential").Preload("Datasources").Preload("LLMs").Preload("Tools")
	if namespace == "" {
		// Global namespace - only global apps
		query = query.Where("namespace = ''")
	} else {
		// Specific namespace - global + matching namespace
		query = query.Where("(namespace = '' OR namespace = ?)", namespace)
	}
	
	if err := query.Find(&apps).Error; err != nil {
		return nil, err
	}

	return apps, nil
}

// GetActiveAppsInNamespace returns active apps in a specific namespace (including global)
func (s *Service) GetActiveAppsInNamespace(namespace string) ([]models.App, error) {
	var apps []models.App

	query := s.DB.Preload("Credential").Preload("Datasources").Preload("LLMs").Preload("Tools").Where("is_active = ?", true)
	if namespace == "" {
		// Global namespace - only global apps
		query = query.Where("namespace = ''")
	} else {
		// Specific namespace - global + matching namespace
		query = query.Where("(namespace = '' OR namespace = ?)", namespace)
	}

	if err := query.Find(&apps).Error; err != nil {
		return nil, err
	}

	return apps, nil
}

// --- Pluggable Resource Types ---

// PluginResourceSelection represents plugin resources to associate with an app.
type PluginResourceSelection struct {
	PluginID         uint     `json:"plugin_id"`
	ResourceTypeSlug string   `json:"resource_type_slug"`
	InstanceIDs      []string `json:"instance_ids"`
}

// ErrResourceNotAppGranted is returned when an App would be bound to a plugin
// resource instance that an App credential does not grant access to
// (models.PluginResourceType.AccessGrantedViaApp is false and the instance
// does not override it). Binding such a resource grants nothing, so the
// platform refuses new bindings rather than record a promise it cannot keep.
var ErrResourceNotAppGranted = errors.New("resource access is not granted through apps")

// rejectNonAppGranted refuses instance IDs of a resource type that an App
// credential does not grant access to. Instances already bound to appID (when
// given) are exempt, so an update that resends an App's existing bindings, or
// omits the type, keeps them; only new bindings are refused. Per-instance
// overrides from the plugin are honoured when the plugin manager can be asked.
func (s *Service) rejectNonAppGranted(appID *uint, prt *models.PluginResourceType, instanceIDs []string) error {
	if prt == nil || len(instanceIDs) == 0 {
		return nil
	}
	existing := map[string]bool{}
	if appID != nil {
		var rows []models.AppPluginResource
		if err := s.DB.Where("app_id = ? AND plugin_resource_type_id = ?", *appID, prt.ID).Find(&rows).Error; err != nil {
			return fmt.Errorf("load existing plugin resources for app %d: %w", *appID, err)
		}
		for _, r := range rows {
			existing[r.InstanceID] = true
		}
	}
	var details map[string]instanceDetail
	for _, id := range instanceIDs {
		if existing[id] {
			continue
		}
		if prt.AccessGrantedViaApp {
			// The type grants access; only an explicit instance override
			// can revoke it, and that needs the plugin.
			if details == nil {
				details = s.fetchInstanceDetails(prt.PluginID, prt.Slug, instanceIDs)
			}
			if d, ok := details[id]; ok && !models.EffectiveInstanceAccessGrantedViaApp(true, d.AccessGrantedViaApp) {
				return fmt.Errorf("%w: %s/%s instance %s", ErrResourceNotAppGranted, prt.Slug, prt.Name, id)
			}
			continue
		}
		if details == nil {
			details = s.fetchInstanceDetails(prt.PluginID, prt.Slug, instanceIDs)
		}
		if d, ok := details[id]; ok && models.EffectiveInstanceAccessGrantedViaApp(false, d.AccessGrantedViaApp) {
			continue
		}
		return fmt.Errorf("%w: %s/%s instance %s", ErrResourceNotAppGranted, prt.Slug, prt.Name, id)
	}
	return nil
}

// rejectChatOnlyTools refuses tools an App credential cannot reach: a tool with
// both gateway access methods (REST and MCP) switched off is chat only, and
// binding it to an App grants nothing. Tools already bound to appID (when
// given) are exempt, as in rejectNonAppGranted: an update resends the App's
// whole tool list, and a tool an admin switched off later must not block every
// other edit of the App. The gateway refuses such a tool at request time.
func (s *Service) rejectChatOnlyTools(appID *uint, toolIDs []uint) error {
	ids := uniqueUintIDs(toolIDs)
	if len(ids) == 0 {
		return nil
	}
	existing := map[uint]bool{}
	if appID != nil {
		var bound []uint
		if err := s.DB.Table("app_tools").Where("app_id = ?", *appID).Pluck("tool_id", &bound).Error; err != nil {
			return fmt.Errorf("load existing tools for app %d: %w", *appID, err)
		}
		for _, id := range bound {
			existing[id] = true
		}
	}
	var tools []models.Tool
	if err := s.DB.Select("id", "name", "tool_type", "rest_access_disabled", "mcp_access_disabled").
		Where("id IN ?", ids).Find(&tools).Error; err != nil {
		return err
	}
	for i := range tools {
		if existing[tools[i].ID] || tools[i].AppGrantable() {
			continue
		}
		return fmt.Errorf("%w: tool %q is chat only (REST and MCP access are off)", ErrResourceNotAppGranted, tools[i].Name)
	}
	return nil
}

// CreateAppWithResources creates an app with both built-in and plugin resource associations.
// It extends CreateApp with plugin resource binding and generalized privacy validation.
func (s *Service) CreateAppWithResources(
	name, description string,
	userID uint,
	datasourceIDs []uint,
	llmIDs []uint,
	toolIDs []uint,
	monthlyBudget *float64,
	budgetStartDate *time.Time,
	metadata map[string]interface{},
	pluginResources []PluginResourceSelection,
	opts ...AppOption,
) (*models.App, error) {
	// Collect privacy scores from plugin resources via plugin RPC
	var pluginScores []int
	for _, pr := range pluginResources {
		prt, err := s.GetPluginResourceTypeByPluginAndSlug(pr.PluginID, pr.ResourceTypeSlug)
		if err != nil {
			return nil, fmt.Errorf("unknown resource type %s for plugin %d: %w", pr.ResourceTypeSlug, pr.PluginID, err)
		}
		if err := s.rejectNonAppGranted(nil, prt, pr.InstanceIDs); err != nil {
			return nil, err
		}
		if !prt.HasPrivacyScore {
			continue
		}
		scores, err := s.collectPluginResourcePrivacyScores(pr.PluginID, pr.ResourceTypeSlug, pr.InstanceIDs)
		if err != nil {
			return nil, fmt.Errorf("failed to collect privacy scores for %s: %w", pr.ResourceTypeSlug, err)
		}
		pluginScores = append(pluginScores, scores...)
	}

	// Validate privacy scores (built-in + plugin + routers)
	routerProviders, err := s.routerProvidersFor(resolveAppOptions(opts), nil)
	if err != nil {
		return nil, err
	}
	if err := s.validatePrivacyScoresWithPluginResources(datasourceIDs, llmIDs, toolIDs, pluginScores, routerProviders...); err != nil {
		return nil, err
	}

	// Create the app with built-in resources (reuse existing logic)
	app, err := s.CreateApp(name, description, userID, datasourceIDs, llmIDs, toolIDs, monthlyBudget, budgetStartDate, metadata, opts...)
	if err != nil {
		return nil, err
	}

	// Bind plugin resources
	for _, pr := range pluginResources {
		prt, err := s.GetPluginResourceTypeByPluginAndSlug(pr.PluginID, pr.ResourceTypeSlug)
		if err != nil {
			return nil, fmt.Errorf("unknown resource type %s: %w", pr.ResourceTypeSlug, err)
		}
		if err := s.SetAppPluginResources(app.ID, prt.ID, pr.InstanceIDs, opts...); err != nil {
			return nil, fmt.Errorf("failed to set plugin resources for type %s: %w", pr.ResourceTypeSlug, err)
		}
	}

	// Emit plugin resources changed event after all bindings succeed
	if s.SystemEvents != nil && len(pluginResources) > 0 {
		s.SystemEvents.EmitAppPluginResourcesChanged(app.ID, app.UserID)
	}

	return app, nil
}

// UpdateAppWithResources updates an app with both built-in and plugin resource associations.
func (s *Service) UpdateAppWithResources(
	id uint,
	name, description string,
	userID uint,
	datasourceIDs []uint,
	llmIDs []uint,
	toolIDs []uint,
	monthlyBudget *float64,
	budgetStartDate *time.Time,
	metadata map[string]interface{},
	pluginResources []PluginResourceSelection,
	opts ...AppOption,
) (*models.App, error) {
	// Collect privacy scores from plugin resources via plugin RPC
	var pluginScores []int
	for _, pr := range pluginResources {
		prt, err := s.GetPluginResourceTypeByPluginAndSlug(pr.PluginID, pr.ResourceTypeSlug)
		if err != nil {
			return nil, fmt.Errorf("unknown resource type %s for plugin %d: %w", pr.ResourceTypeSlug, pr.PluginID, err)
		}
		// Existing bindings survive; only new ones are subject to the check.
		if err := s.rejectNonAppGranted(&id, prt, pr.InstanceIDs); err != nil {
			return nil, err
		}
		if !prt.HasPrivacyScore {
			continue
		}
		scores, err := s.collectPluginResourcePrivacyScores(pr.PluginID, pr.ResourceTypeSlug, pr.InstanceIDs)
		if err != nil {
			return nil, fmt.Errorf("failed to collect privacy scores for %s: %w", pr.ResourceTypeSlug, err)
		}
		pluginScores = append(pluginScores, scores...)
	}

	// Validate privacy scores (built-in + plugin + routers)
	var existingApp *models.App
	if existing, err := s.GetAppByID(id); err == nil {
		existingApp = existing
	}
	routerProviders, err := s.routerProvidersFor(resolveAppOptions(opts), existingApp)
	if err != nil {
		return nil, err
	}
	if err := s.validatePrivacyScoresWithPluginResources(datasourceIDs, llmIDs, toolIDs, pluginScores, routerProviders...); err != nil {
		return nil, err
	}

	// Update the app with built-in resources (reuse existing logic)
	app, err := s.UpdateApp(id, name, description, userID, datasourceIDs, llmIDs, toolIDs, monthlyBudget, budgetStartDate, metadata, opts...)
	if err != nil {
		return nil, err
	}

	// Update plugin resources
	for _, pr := range pluginResources {
		prt, err := s.GetPluginResourceTypeByPluginAndSlug(pr.PluginID, pr.ResourceTypeSlug)
		if err != nil {
			return nil, fmt.Errorf("unknown resource type %s: %w", pr.ResourceTypeSlug, err)
		}
		reset, err := s.SetAppPluginResourcesReportingReset(app.ID, prt.ID, pr.InstanceIDs, opts...)
		if err != nil {
			return nil, fmt.Errorf("failed to set plugin resources for type %s: %w", pr.ResourceTypeSlug, err)
		}
		if reset {
			app.GuardrailCapabilityReset = true
			app.GuardrailCapability = ""
		}
	}

	// Emit plugin resources changed event after all bindings succeed
	if s.SystemEvents != nil && len(pluginResources) > 0 {
		s.SystemEvents.EmitAppPluginResourcesChanged(app.ID, app.UserID)
	}

	return app, nil
}

// collectPluginResourcePrivacyScores fetches privacy scores for specific instances
// from the plugin via ListResourceInstances RPC. Returns a score for each requested
// instance. If the plugin manager is unavailable, returns an empty slice (skips validation).
func (s *Service) collectPluginResourcePrivacyScores(pluginID uint, slug string, instanceIDs []string) ([]int, error) {
	if s.AIStudioPluginManager == nil {
		// Plugin manager not available (e.g., in tests) — skip score collection
		return nil, nil
	}

	instances, err := s.AIStudioPluginManager.ListResourceInstances(pluginID, slug)
	if err != nil {
		// Plugin may not be loaded (e.g., during startup or tests) — skip score collection
		return nil, nil
	}

	// Build lookup
	scoreMap := make(map[string]int32)
	for _, inst := range instances {
		scoreMap[inst.Id] = inst.PrivacyScore
	}

	// Collect scores for requested instances
	var scores []int
	for _, id := range instanceIDs {
		if score, ok := scoreMap[id]; ok {
			scores = append(scores, int(score))
		}
	}
	return scores, nil
}
