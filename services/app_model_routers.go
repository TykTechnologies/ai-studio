package services

import (
	"errors"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Model Routers as App assets.
//
// A router is published like an LLM: it sits in LLM catalogues, teams are
// granted the catalogues, and an App is granted the router. The grant lets the
// App reach every LLM the router can pick, but only through the router (the
// gateway enforces that; see proxy/router.go). For the privacy rule a router
// is a provider like an LLM, scored by the least private LLM it can reach:
// whatever an App sends through the router may end up there.

// ErrModelRouterNotVisible is returned when an App would be granted a Model
// Router the caller's teams cannot see, or one that is not active.
var ErrModelRouterNotVisible = errors.New("model router is not available to this app")

// AppOption adjusts an App create or update.
type AppOption func(*appOptions)

type appOptions struct {
	// modelRouterIDs replaces the App's router grants when set; nil leaves
	// them as they are (an update) or empty (a create).
	modelRouterIDs *[]uint
	// semanticRouterIDs is the same for Semantic Router grants.
	semanticRouterIDs *[]uint
	// teamID attributes the App to this team instead of the owner's
	// resolved budget team (see WithAppTeam).
	teamID *uint
	// tracing replaces the App's agent tracing overrides when set.
	tracing *models.AppTracingSettings
	// capabilityActor is who changes the App's resources, for the guardrail
	// capability reset (see WithCapabilityActor); nil is an unknown caller.
	capabilityActor *capabilityActor
	// selfService marks a create made by the App's owner (portal, plugin
	// SDK) rather than an administrator; see WithSelfService.
	selfService bool
	// awaitsProjectPin lets an unpinned App be created under
	// require_project without counting as self-service; see
	// WithAwaitingProjectPin.
	awaitsProjectPin bool
	// workspaceID is the Workspace a new App lands in (WithAppWorkspace);
	// nil leaves it to the create hook (0: the Default).
	workspaceID *uint
	// externalRef is the App's external_id and managed_by
	// (WithAppExternalRef).
	externalRef models.ExternalRef
	// budgetPeriod is the App's budget period when set
	// (WithAppBudgetPeriod).
	budgetPeriod *budget.PeriodKind
	// projectSet and projectID pin the App to a project, or unpin it
	// (projectID nil); see WithAppProject.
	projectSet bool
	projectID  *uint
	// projectHost marks a change made by the projects service, which the
	// member App guard lets through (asProjectHost).
	projectHost bool
	// memberProjectID makes a new App the member App of that project
	// (asMemberApp).
	memberProjectID *uint
	// created tells how far the creation of an App got, so that a caller can
	// remove it when a later step fails (CreateMemberApp).
	created *createdApp
	// agent makes a new App an agent, or changes an agent's fields
	// (WithAgent).
	agent *AgentSpec
}

// createdApp is how far the creation of an App got.
type createdApp struct {
	id        uint // its row is stored; 0 before that
	announced bool // system.app.created was sent
}

// WithAppExternalRef sets a new App's external_id and managed_by (POST,
// PUT by external_id). On an update, a non-empty external_id is set once
// while the App has none (adoption; changing one is
// models.ErrExternalIDImmutable) and a non-empty managed_by replaces the
// stored one; empty fields keep the stored values.
func WithAppExternalRef(ref models.ExternalRef) AppOption {
	return func(o *appOptions) { o.externalRef = ref }
}

// WithAppWorkspace lands a new App in the Workspace (Enterprise Workspaces,
// the API's landing rule). It has no effect on an update: a move is the
// API's explicit workspace_id change.
func WithAppWorkspace(workspaceID uint) AppOption {
	return func(o *appOptions) { o.workspaceID = &workspaceID }
}

func resolveAppOptions(opts []AppOption) appOptions {
	var o appOptions
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}
	return o
}

// WithSelfService marks an App create as self-service (portal, plugin SDK),
// which the entitlements service also holds to the per-user App quota.
// Administrator creates leave it out.
func WithSelfService() AppOption {
	return func(o *appOptions) { o.selfService = true }
}

// WithAwaitingProjectPin creates an App unpinned under require_project, to
// wait for an administrator to pin and approve it, as a self-service create
// may, without the per-user App quota (token auto-provisioning, whose Apps
// all belong to one system user).
func WithAwaitingProjectPin() AppOption {
	return func(o *appOptions) { o.awaitsProjectPin = true }
}

// WithModelRouters sets the App's Model Router grants. Callers check
// visibility first (ValidateModelRouterBindings).
func WithModelRouters(ids []uint) AppOption {
	return func(o *appOptions) {
		cp := uniqueUintIDs(ids)
		o.modelRouterIDs = &cp
	}
}

// ValidateModelRouterBindings checks that every router may be granted by this
// user: active, and in an LLM catalogue one of the user's teams holds (an
// administrator may grant any active router). It returns the routers in the
// order given.
func (s *Service) ValidateModelRouterBindings(userID uint, isAdmin bool, routerIDs []uint) ([]models.ModelRouter, error) {
	ids := uniqueUintIDs(routerIDs)
	if len(ids) == 0 {
		return nil, nil
	}
	q := s.DB.Model(&models.ModelRouter{})
	if isAdmin {
		q = q.Where("model_routers.active = ?", true)
	} else {
		q = models.AccessibleModelRouterQuery(s.DB, userID)
	}
	var routers []models.ModelRouter
	if err := q.Where("model_routers.id IN ?", ids).Group("model_routers.id").Find(&routers).Error; err != nil {
		return nil, err
	}
	byID := make(map[uint]models.ModelRouter, len(routers))
	for _, r := range routers {
		byID[r.ID] = r
	}
	out := make([]models.ModelRouter, 0, len(ids))
	for _, id := range ids {
		r, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("%w: router %d", ErrModelRouterNotVisible, id)
		}
		out = append(out, r)
	}
	return out, nil
}

// ModelRouterReachableLLMs lists the active LLMs behind a router's active
// vendors: what a grant of the router lets an App reach.
func (s *Service) ModelRouterReachableLLMs(routerID uint) ([]models.LLM, error) {
	var llms []models.LLM
	err := s.DB.Model(&models.LLM{}).
		Joins("JOIN pool_vendors ON pool_vendors.llm_id = llms.id AND pool_vendors.deleted_at IS NULL").
		Joins("JOIN model_pools ON model_pools.id = pool_vendors.pool_id AND model_pools.deleted_at IS NULL").
		Where("model_pools.router_id = ? AND pool_vendors.active = ? AND llms.active = ?", routerID, true, true).
		Group("llms.id").
		Order("llms.name").
		Find(&llms).Error
	return llms, err
}

// modelRouterProviders scores routers as providers for the privacy rule, in
// one query: each router at the lowest privacy score among the LLMs it can
// reach (models.ModelRouterPrivacySQL). A router that reaches none is left
// out; it cannot carry anything anywhere.
func (s *Service) modelRouterProviders(routerIDs []uint) ([]privacyResource, error) {
	ids := uniqueUintIDs(routerIDs)
	if len(ids) == 0 {
		return nil, nil
	}
	var routers []models.ModelRouter
	if err := s.DB.Select("id", "name").Where("id IN ?", ids).Find(&routers).Error; err != nil {
		return nil, err
	}
	if len(routers) != len(ids) {
		return nil, fmt.Errorf("%w: one or more model routers do not exist", ErrModelRouterNotVisible)
	}
	scores, err := models.ModelRouterPrivacyScores(s.DB, ids)
	if err != nil {
		return nil, err
	}
	var out []privacyResource
	for _, r := range routers {
		if score, ok := scores[r.ID]; ok {
			out = append(out, privacyResource{Name: r.Name, Score: score})
		}
	}
	return out, nil
}

// routerProvidersFor is the router side of an App's privacy check: the
// routers (of either kind) the change sets, or, for a kind it leaves alone,
// the ones the App already holds (existing is nil for a new App).
func (s *Service) routerProvidersFor(o appOptions, existing *models.App) ([]privacyResource, error) {
	var modelIDs, semanticIDs []uint
	if o.modelRouterIDs != nil {
		modelIDs = *o.modelRouterIDs
	} else if existing != nil {
		for _, r := range existing.ModelRouters {
			modelIDs = append(modelIDs, r.ID)
		}
	}
	if o.semanticRouterIDs != nil {
		semanticIDs = *o.semanticRouterIDs
	} else if existing != nil {
		for _, r := range existing.SemanticRouters {
			semanticIDs = append(semanticIDs, r.ID)
		}
	}
	out, err := s.modelRouterProviders(modelIDs)
	if err != nil {
		return nil, err
	}
	sem, err := s.semanticRouterProviders(semanticIDs)
	if err != nil {
		return nil, err
	}
	return append(out, sem...), nil
}

// setAppRouterGrants applies the router grants the change sets. On a create
// an empty list is a no-op; on an update it clears the grants.
func setAppRouterGrants(db *gorm.DB, app *models.App, o appOptions, create bool) error {
	if o.modelRouterIDs != nil && (!create || len(*o.modelRouterIDs) > 0) {
		if err := setAppModelRouters(db, app, *o.modelRouterIDs); err != nil {
			return err
		}
	}
	if o.semanticRouterIDs != nil && (!create || len(*o.semanticRouterIDs) > 0) {
		if err := setAppSemanticRouters(db, app, *o.semanticRouterIDs); err != nil {
			return err
		}
	}
	return nil
}

// setAppModelRouters replaces the App's router grants.
func setAppModelRouters(db *gorm.DB, app *models.App, ids []uint) error {
	var routers []models.ModelRouter
	if len(ids) > 0 {
		if err := db.Where("id IN ?", ids).Find(&routers).Error; err != nil {
			return err
		}
	}
	if err := db.Model(app).Association("ModelRouters").Replace(routers); err != nil {
		return fmt.Errorf("failed to set app model routers: %w", err)
	}
	return nil
}

// SetModelRouterCatalogues replaces the LLM catalogues a router is published
// in. Every catalogue must exist.
func (s *Service) SetModelRouterCatalogues(routerID uint, catalogueIDs []uint) ([]models.Catalogue, error) {
	var router models.ModelRouter
	if err := s.DB.First(&router, routerID).Error; err != nil {
		return nil, err
	}
	ids := uniqueUintIDs(catalogueIDs)
	var catalogues []models.Catalogue
	if len(ids) > 0 {
		if err := s.DB.Where("id IN ?", ids).Find(&catalogues).Error; err != nil {
			return nil, err
		}
		if len(catalogues) != len(ids) {
			return nil, fmt.Errorf("%w: one or more catalogues do not exist", ErrInvalidCatalogueReference)
		}
	}
	if err := s.DB.Model(&router).Association("Catalogues").Replace(catalogues); err != nil {
		return nil, fmt.Errorf("failed to set model router catalogues: %w", err)
	}
	return catalogues, nil
}

// GetModelRouterCatalogues lists the LLM catalogues a router is published in.
func (s *Service) GetModelRouterCatalogues(routerID uint) ([]models.Catalogue, error) {
	var router models.ModelRouter
	if err := s.DB.Preload("Catalogues").First(&router, routerID).Error; err != nil {
		return nil, err
	}
	return router.Catalogues, nil
}

// ErrInvalidCatalogueReference is returned when a catalogue id does not exist.
var ErrInvalidCatalogueReference = errors.New("invalid catalogue reference")
