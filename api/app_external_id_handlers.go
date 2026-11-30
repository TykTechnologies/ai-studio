package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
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
// monthly_budget, budget_start_date and is_active are compared and written
// only when the body sends them (omitted, they keep their stored values,
// so a team or default budget and the publish switch are not fought over);
// so are team_id, tracing, plugin_resources and the Enterprise MCP server
// and router bindings, as on PATCH. The credential is never part of the
// spec: a create mints it as POST does, and an update never touches it.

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
	}
}

// authorizeAppByExternalID applies the object checks of the App routes:
// GET and DELETE those of GET and DELETE /apps/{id} (onObject); an apply's
// are in createAppCore and updateAppCore.
func (a *API) authorizeAppByExternalID(c *gin.Context, op externalIDOp, stored *models.App) bool {
	switch op {
	case externalIDGet:
		return a.requireOnObject(c, &models.App{}, stored.ID, authz.Read("apps"), appNotFound)
	case externalIDDelete:
		return a.requireOnObject(c, &models.App{}, stored.ID, authz.Delete("apps"), appNotFound)
	}
	return true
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
	c.Set(appApplyRequestKey, &req)

	desired := &models.App{
		Name:            attrs.Name,
		Description:     attrs.Description,
		UserID:          attrs.UserID,
		MonthlyBudget:   attrs.MonthlyBudget,
		BudgetStartDate: attrs.BudgetStartDate,
		Metadata:        attrs.Metadata,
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
	return desired, true
}

// appApplyAdapter wires one PUT to Apply through the POST and PATCH cores.
func (a *API) appApplyAdapter(c *gin.Context, req *appApplyRequest, ref models.ExternalRef) services.ApplyAdapter[models.App] {
	return services.ApplyAdapter[models.App]{
		Kind: services.ExternalKindApp,
		Load: func(db *gorm.DB, id uint) (*models.App, error) {
			return a.service.GetAppByID(id)
		},
		Owned: appOwned(req.present),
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
	IsActive        *bool                  `json:"is_active,omitempty"`
	// budgetSent records that monthly_budget was compared (null included).
	BudgetSent bool `json:"budget_sent,omitempty"`
}

// appOwned returns the operator-owned view of an App for a PUT whose body
// sets the attribute keys present.
func appOwned(present map[string]json.RawMessage) func(*models.App) any {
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
		if has("is_active") {
			active := app.IsActive
			spec.IsActive = &active
		}
		return spec
	}
}
