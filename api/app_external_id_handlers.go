package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// The by-external-id routes of Apps (external_id.go):
//
//	PUT    /apps/by-external-id/{external_id}  create or update
//	GET    /apps/by-external-id/{external_id}
//	DELETE /apps/by-external-id/{external_id}
//
// PUT takes the create input of POST /apps, with the relationship
// references also by external_id (llm_external_ids, tool_external_ids,
// datasource_external_ids; one form per relationship, unknown ones are a
// 422 before anything is written). It goes through the same cores as POST
// and PATCH (createAppCore, updateAppCore), so every gate applies.
//
// The operator-owned attributes (full replace, an omitted one is reset):
// name, description, user_id, llm/tool/datasource references and metadata.
// monthly_budget, budget_start_date and is_active are context-derived
// (design 4.4): on create they take POST's defaults (team allocation or
// DEFAULT_APP_BUDGET, active when the caller may publish); on update an
// omitted one keeps its stored value, and a sent one is compared and
// written (a change of is_active needs apps:publish, as on PATCH). So are
// an agent App's agent_type, min_assurance, may_assert_subject and
// assert_subject_pattern, team_id, project_id (null
// unpins), tracing, plugin_resources and the
// Enterprise MCP server and router bindings, as on PATCH. The object
// checks (appUpdateGate) run before the no-op compare. The credential is
// never part of the spec: a create mints it as POST does, and an update
// never touches it.

// appApplyRequestKey holds a PUT's parsed body between decode and apply.
const appApplyRequestKey = "app_apply_request"

type appApplyRequest struct {
	input   AppInput
	present map[string]json.RawMessage
}

// appFullReplaceAttributes are the attributes a PUT always sets: an
// omitted one is reset (empty), not kept.
var appFullReplaceAttributes = []string{"name", "description", "user_id", "llm_ids", "tool_ids", "datasource_ids", "metadata"}

// errAppResponseWritten: the App's create or update core refused the
// request and wrote the response.
var errAppResponseWritten = errors.New("app request refused")

func (a *API) appExternalIDRoutes() externalIDRoutes[models.App] {
	return externalIDRoutes[models.App]{
		resource:  "apps",
		kind:      services.ExternalKindApp,
		decode:    a.decodeAppApply,
		authorize: a.authorizeAppByExternalID,
		apply: func(c *gin.Context, extID string, desired *models.App, managedBy string) (services.ApplyResult[models.App], error) {
			req := c.MustGet(appApplyRequestKey).(*appApplyRequest)
			ref := models.ExternalRef{ExternalID: extID, ManagedBy: managedBy}
			return services.Apply(c.Request.Context(), a.service.DB, a.appApplyAdapter(c, req, ref), extID, desired,
				services.ApplyOptions[models.App]{ManagedBy: managedBy})
		},
		load: func(c *gin.Context, id uint) (*models.App, error) {
			return a.service.GetAppByID(id)
		},
		remove: func(c *gin.Context, app *models.App) error {
			return a.service.DeleteAppNoEvent(app.ID)
		},
		serialize: func(app *models.App) interface{} { return a.serializeAppWithPluginResources(app) },
		idOf:      func(app *models.App) uint { return app.ID },
		updatedAt: func(app *models.App) time.Time { return app.UpdatedAt },
	}
}

// authorizeAppByExternalID applies the object checks of the App routes,
// before the apply looks at the object (a no-op answers with it): GET and
// DELETE those of GET and DELETE /apps/{id} (onObject), an apply to an
// existing App PATCH's (appUpdateGate). A create's are createAppCore's.
func (a *API) authorizeAppByExternalID(c *gin.Context, op externalIDOp, stored *models.App) bool {
	switch op {
	case externalIDGet:
		return a.requireOnObject(c, &models.App{}, stored.ID, authz.Read("apps"), appNotFound)
	case externalIDDelete:
		return a.requireOnObject(c, &models.App{}, stored.ID, authz.Delete("apps"), appNotFound)
	}
	if stored == nil {
		return true
	}
	// A PUT keeps the App in its Workspace; a move is PATCH's.
	if !a.refuseWorkspaceMove(c, stored.WorkspaceID, "App", "/apps/{id}") {
		return false
	}
	_, ok := a.appUpdateGate(c, stored)
	return ok
}

// appExternalRefsInput is the relationship references by external_id of a
// PUT body.
type appExternalRefsInput struct {
	Data struct {
		Attributes struct {
			LLMExternalIDs        *[]string `json:"llm_external_ids"`
			ToolExternalIDs       *[]string `json:"tool_external_ids"`
			DatasourceExternalIDs *[]string `json:"datasource_external_ids"`
		} `json:"attributes"`
	} `json:"data"`
}

// decodeAppApply binds a PUT body: the create input, its references by
// external_id resolved to ids, and the desired App for the no-op compare.
func (a *API) decodeAppApply(c *gin.Context) (*models.App, bool) {
	var req appApplyRequest
	if err := c.ShouldBindBodyWith(&req.input, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	present, err := boundAttributeKeys(c)
	if err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	req.present = present
	var refs appExternalRefsInput
	if err := c.ShouldBindBodyWith(&refs, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	attrs := &req.input.Data.Attributes
	// Resolving references reveals which exist: the caller must be allowed
	// to read the member types first, as for numeric ids.
	if !a.requireAppMemberRead(c, markIfSent(refs.Data.Attributes.LLMExternalIDs),
		markIfSent(refs.Data.Attributes.ToolExternalIDs), markIfSent(refs.Data.Attributes.DatasourceExternalIDs)) {
		return nil, false
	}
	for _, r := range []struct {
		idsKey, extKey string
		ext            *[]string
		kind           services.ExternalKind
		ids            *[]uint
	}{
		{"llm_ids", "llm_external_ids", refs.Data.Attributes.LLMExternalIDs, services.ExternalKindLLM, &attrs.LLMIDs},
		{"tool_ids", "tool_external_ids", refs.Data.Attributes.ToolExternalIDs, services.ExternalKindTool, &attrs.ToolIDs},
		{"datasource_ids", "datasource_external_ids", refs.Data.Attributes.DatasourceExternalIDs, services.ExternalKindDatasource, &attrs.DatasourceIDs},
	} {
		if r.ext == nil {
			continue
		}
		if _, both := present[r.idsKey]; both {
			simpleError(c, http.StatusBadRequest, "Bad Request", r.idsKey+" and "+r.extKey+" are the same relationship: send one")
			return nil, false
		}
		ids, err := services.ResolveExternalIDs(a.service.DB, r.kind, *r.ext)
		if err != nil {
			a.writeExternalIDError(c, r.kind, "", err)
			return nil, false
		}
		if ids == nil {
			ids = []uint{}
		}
		*r.ids = ids
		req.present[r.idsKey] = json.RawMessage("[]")
	}
	if attrs.Name == "" {
		simpleError(c, http.StatusBadRequest, "Bad Request", "Name is required")
		return nil, false
	}
	// Numeric references are checked by the create and update cores, after
	// their permission gates (a no-op stores no unknown ones).
	c.Set(appApplyRequestKey, &req)

	desired := &models.App{
		Name:            attrs.Name,
		Description:     attrs.Description,
		UserID:          attrs.UserID,
		MonthlyBudget:   attrs.MonthlyBudget,
		BudgetStartDate: attrs.BudgetStartDate,
		Metadata:        attrs.Metadata,
	}
	if attrs.BudgetPeriod != nil {
		desired.BudgetPeriod = *attrs.BudgetPeriod
	}
	if attrs.IsActive != nil {
		desired.IsActive = *attrs.IsActive
	}
	for _, id := range attrs.LLMIDs {
		desired.LLMs = append(desired.LLMs, models.LLM{ID: id})
	}
	for _, id := range attrs.ToolIDs {
		desired.Tools = append(desired.Tools, models.Tool{ID: id})
	}
	for _, id := range attrs.DatasourceIDs {
		desired.Datasources = append(desired.Datasources, models.Datasource{ID: id})
	}
	if attrs.AgentType != nil {
		desired.AgentType = *attrs.AgentType
	}
	if attrs.MinAssurance != nil {
		desired.MinAssurance = *attrs.MinAssurance
	}
	if attrs.MayAssertSubject != nil {
		desired.MayAssertSubject = *attrs.MayAssertSubject
	}
	if attrs.AssertSubjectPattern != nil {
		// A pattern that is not valid is refused by the update core.
		desired.AssertSubjectPattern = *attrs.AssertSubjectPattern
		if p, err := authidentity.NormalizeSubjectPattern(*attrs.AssertSubjectPattern); err == nil {
			desired.AssertSubjectPattern = p
		}
	}
	desired.TeamID = attrs.TeamID
	desired.ProjectID = attrs.ProjectID
	if attrs.Tracing != nil {
		desired.Tracing = *attrs.Tracing
	}
	if attrs.MCPServerIDs != nil {
		for _, id := range *attrs.MCPServerIDs {
			m := models.MCPServer{}
			m.ID = id
			desired.MCPServers = append(desired.MCPServers, m)
		}
	}
	if attrs.ModelRouterIDs != nil {
		for _, id := range *attrs.ModelRouterIDs {
			desired.ModelRouters = append(desired.ModelRouters, models.ModelRouter{ID: id})
		}
	}
	if attrs.SemanticRouterIDs != nil {
		for _, id := range *attrs.SemanticRouterIDs {
			desired.SemanticRouters = append(desired.SemanticRouters, models.SemanticRouter{ID: id})
		}
	}
	return desired, true
}

// appApplyAdapter wires one PUT to Apply through the POST and PATCH cores.
func (a *API) appApplyAdapter(c *gin.Context, req *appApplyRequest, ref models.ExternalRef) services.ApplyAdapter[models.App] {
	return services.ApplyAdapter[models.App]{
		Kind: services.ExternalKindApp,
		Load: func(db *gorm.DB, id uint) (*models.App, error) {
			return a.service.GetAppByID(id)
		},
		Owned: a.appOwned(req),
		Create: func(db *gorm.DB, desired *models.App) (*models.App, error) {
			app, ok := a.createAppCore(c, &req.input, ref)
			if !ok {
				return nil, errAppResponseWritten
			}
			return app, nil
		},
		Update: func(db *gorm.DB, stored, desired *models.App) (*models.App, error) {
			present := make(map[string]json.RawMessage, len(req.present)+len(appFullReplaceAttributes))
			for k, v := range req.present {
				present[k] = v
			}
			for _, k := range appFullReplaceAttributes {
				present[k] = json.RawMessage("null")
			}
			app, ok := a.updateAppCore(c, stored.ID, &req.input, present, ref)
			if !ok {
				return nil, errAppResponseWritten
			}
			return app, nil
		},
		// The cores emit the App's events and do its follow-up writes.
	}
}

// appSpec is an App's operator-owned view (see the routes' comment).
type appSpec struct {
	Name            string                 `json:"name"`
	Description     string                 `json:"description"`
	UserID          uint                   `json:"user_id"`
	LLMIDs          []uint                 `json:"llm_ids"`
	ToolIDs         []uint                 `json:"tool_ids"`
	DatasourceIDs   []uint                 `json:"datasource_ids"`
	Metadata        map[string]interface{} `json:"metadata"`
	MonthlyBudget   *float64               `json:"monthly_budget,omitempty"`
	BudgetStartDate *string                `json:"budget_start_date,omitempty"`
	BudgetPeriod    *string                `json:"budget_period,omitempty"`
	IsActive        *bool                  `json:"is_active,omitempty"`
	// Compared only when the body sends them (as PATCH writes them).
	TeamID            *uint                      `json:"team_id,omitempty"`
	TeamSent          bool                       `json:"team_sent,omitempty"`
	ProjectID         *uint                      `json:"project_id,omitempty"` // null unpins
	ProjectSent       bool                       `json:"project_sent,omitempty"`
	Tracing           *models.AppTracingSettings `json:"tracing,omitempty"`
	PluginResources   map[string][]string        `json:"plugin_resources,omitempty"`
	MCPServerIDs      []uint                     `json:"mcp_server_ids,omitempty"`
	ModelRouterIDs    []uint                     `json:"model_router_ids,omitempty"`
	SemanticRouterIDs []uint                     `json:"semantic_router_ids,omitempty"`
	// AgentType, MinAssurance, MayAssertSubject and AssertSubjectPattern are
	// an agent App's, compared when sent.
	AgentType            *string `json:"agent_type,omitempty"`
	MinAssurance         *string `json:"min_assurance,omitempty"`
	MayAssertSubject     *bool   `json:"may_assert_subject,omitempty"`
	AssertSubjectPattern *string `json:"assert_subject_pattern,omitempty"`
	// budgetSent records that monthly_budget was compared (null included).
	BudgetSent bool `json:"budget_sent,omitempty"`
}

// appOwned returns the operator-owned view of an App for a PUT whose body
// sets the attribute keys req.present. The desired App (no id) takes its
// plugin resources from the request, a stored one from the database.
func (a *API) appOwned(req *appApplyRequest) func(*models.App) any {
	present := req.present
	attrs := &req.input.Data.Attributes
	has := func(k string) bool { _, ok := present[k]; return ok }
	return func(app *models.App) any {
		spec := appSpec{
			Name:        app.Name,
			Description: app.Description,
			UserID:      app.UserID,
			LLMIDs:      []uint{},
			ToolIDs:     []uint{},
			Metadata:    map[string]interface{}{},
		}
		spec.DatasourceIDs = []uint{}
		for _, l := range app.LLMs {
			spec.LLMIDs = append(spec.LLMIDs, l.ID)
		}
		for _, t := range app.Tools {
			spec.ToolIDs = append(spec.ToolIDs, t.ID)
		}
		for _, d := range app.Datasources {
			spec.DatasourceIDs = append(spec.DatasourceIDs, d.ID)
		}
		slices.Sort(spec.LLMIDs)
		slices.Sort(spec.ToolIDs)
		slices.Sort(spec.DatasourceIDs)
		for k, v := range app.Metadata {
			if k != services.AppGovernanceFlagsKey {
				spec.Metadata[k] = v
			}
		}
		if has("monthly_budget") {
			spec.BudgetSent = true
			spec.MonthlyBudget = app.MonthlyBudget
		}
		if has("budget_start_date") && app.BudgetStartDate != nil {
			s := app.BudgetStartDate.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
			spec.BudgetStartDate = &s
		}
		if has("budget_period") {
			period := app.BudgetPeriod
			spec.BudgetPeriod = &period
		}
		if has("is_active") {
			active := app.IsActive
			spec.IsActive = &active
		}
		if has("team_id") {
			spec.TeamSent, spec.TeamID = true, app.TeamID
		}
		if has("project_id") {
			spec.ProjectSent, spec.ProjectID = true, app.ProjectID
		}
		if has("tracing") {
			tracing := app.Tracing
			spec.Tracing = &tracing
		}
		if attrs.AgentType != nil {
			agentType := app.AgentType
			spec.AgentType = &agentType
		}
		if attrs.MinAssurance != nil {
			minAssurance := app.MinAssurance
			spec.MinAssurance = &minAssurance
		}
		if attrs.MayAssertSubject != nil {
			may := app.MayAssertSubject
			spec.MayAssertSubject = &may
		}
		if attrs.AssertSubjectPattern != nil {
			pattern := app.AssertSubjectPattern
			spec.AssertSubjectPattern = &pattern
		}
		idsOf := func(n int, id func(int) uint) []uint {
			out := make([]uint, 0, n)
			for i := 0; i < n; i++ {
				out = append(out, id(i))
			}
			slices.Sort(out)
			return out
		}
		if has("mcp_server_ids") {
			spec.MCPServerIDs = idsOf(len(app.MCPServers), func(i int) uint { return app.MCPServers[i].ID })
		}
		if has("model_router_ids") {
			spec.ModelRouterIDs = idsOf(len(app.ModelRouters), func(i int) uint { return app.ModelRouters[i].ID })
		}
		if has("semantic_router_ids") {
			spec.SemanticRouterIDs = idsOf(len(app.SemanticRouters), func(i int) uint { return app.SemanticRouters[i].ID })
		}
		if has("plugin_resources") {
			spec.PluginResources = map[string][]string{}
			if app.ID == 0 {
				for _, pr := range req.input.Data.Attributes.PluginResources {
					k := fmt.Sprintf("%d/%s", pr.PluginID, pr.ResourceTypeSlug)
					spec.PluginResources[k] = append(spec.PluginResources[k], pr.InstanceIDs...)
				}
			} else if aprs, err := a.service.GetAppPluginResources(app.ID); err == nil {
				for _, apr := range aprs {
					if apr.PluginResourceType == nil {
						continue
					}
					k := fmt.Sprintf("%d/%s", apr.PluginResourceType.PluginID, apr.PluginResourceType.Slug)
					spec.PluginResources[k] = append(spec.PluginResources[k], apr.InstanceID)
				}
			}
			for k, v := range spec.PluginResources {
				if len(v) == 0 {
					delete(spec.PluginResources, k)
					continue
				}
				slices.Sort(v)
			}
		}
		return spec
	}
}

// requireAppReferencesExist checks, before anything is written (design
// 4.4), that every id an App's create or update input references exists:
// an unknown one is a 422 naming it, as an unknown external_id is. POST,
// PATCH and PUT by external_id share it through the create and update
// cores, which call it after their permission gates.
//
// The owner counts when it is set or changed: stored is the App before an
// update, nil on create. An App whose owner was deleted since can still be
// edited. No owner (0) is as before.
func (a *API) requireAppReferencesExist(c *gin.Context, input *AppInput, stored *models.App) bool {
	attrs := &input.Data.Attributes
	if attrs.UserID != 0 && (stored == nil || stored.UserID != attrs.UserID) {
		err := services.RequireLiveIDs(a.service.DB, "user", []uint{attrs.UserID})
		var unknown *services.ErrUnknownReferences
		if errors.As(err, &unknown) {
			writeExternalIDErrorBody(c, http.StatusUnprocessableEntity, "Unknown References",
				fmt.Sprintf("there is no user with id %d to own the App", attrs.UserID),
				map[string]interface{}{"kind": unknown.Kind, "missing": unknown.Missing})
			return false
		}
		if err != nil {
			a.writeExternalIDError(c, "user", "", err)
			return false
		}
	}
	for _, ref := range []struct {
		kind services.ExternalKind
		ids  []uint
	}{
		{services.ExternalKindLLM, attrs.LLMIDs},
		{services.ExternalKindTool, attrs.ToolIDs},
		{services.ExternalKindDatasource, attrs.DatasourceIDs},
		{"mcp_server", derefIDs(attrs.MCPServerIDs)},
		{"model_router", derefIDs(attrs.ModelRouterIDs)},
		{"semantic_router", derefIDs(attrs.SemanticRouterIDs)},
	} {
		if err := services.RequireLiveIDs(a.service.DB, ref.kind, ref.ids); err != nil {
			a.writeExternalIDError(c, ref.kind, "", err)
			return false
		}
	}
	return true
}

// markIfSent stands for a non-empty list of external_id references when
// deciding which member types the caller must be able to read.
func markIfSent(ext *[]string) []uint {
	if ext == nil || len(*ext) == 0 {
		return nil
	}
	return []uint{0}
}

func derefIDs(ids *[]uint) []uint {
	if ids == nil {
		return nil
	}
	return *ids
}
