package api

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/gin-gonic/gin"
)

// agentResponse is an agent on the admin API. The fields of the embedded
// model keep their names (CreatedAt and UpdatedAt included, which clients
// may read); created_at and updated_at are the names every other object
// uses, and app carries summaries of what the App may use (TAS-143).
type agentResponse struct {
	*models.AgentConfig
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
	App       *agentAppResponse `json:"app,omitempty"`
}

// agentAppResponse is an agent's App. Its LLMs, tools and datasources are
// summaries only: the models serialise API keys, endpoints, auth keys and
// connection strings, so they must never be placed in a response.
type agentAppResponse struct {
	*models.App
	LLMs        []agentLLMSummary        `json:"llms"`
	Tools       []agentToolSummary       `json:"tools"`
	Datasources []agentDatasourceSummary `json:"datasources"`
}

type agentLLMSummary struct {
	ID     uint   `json:"id"`
	Name   string `json:"name"`
	Vendor string `json:"vendor"`
}

type agentToolSummary struct {
	ID       uint   `json:"id"`
	Name     string `json:"name"`
	ToolType string `json:"tool_type"`
}

type agentDatasourceSummary struct {
	ID           uint   `json:"id"`
	Name         string `json:"name"`
	DBSourceType string `json:"db_source_type"`
}

// appResourceRow is one resource linked to an App. Kind is the vendor or
// type.
type appResourceRow struct {
	AppID       uint
	ID          uint
	Name        string
	Kind        string
	WorkspaceID uint
}

// appResourceRows reads the resources of the Apps the caller may see, by App
// id, in one query. Only the columns of appResourceRow are read, so no
// credential leaves the database.
//
// LLMs, tools and datasources are read-global (D4): read held in any
// Workspace shows them all, and without it none are shown.
func (a *API) appResourceRows(c *gin.Context, model interface{}, resource, table, joinTable, joinColumn, kindColumn string, appIDs []uint) (map[uint][]appResourceRow, error) {
	out := map[uint][]appResourceRow{}
	if len(appIDs) == 0 || !a.holdsAnywhere(c, authz.Read(resource)) {
		return out, nil
	}
	var rows []appResourceRow
	err := a.service.DB.Model(model).
		Select(joinTable+".app_id AS app_id, "+table+".id AS id, "+table+".name AS name, "+table+"."+kindColumn+" AS kind, "+table+".workspace_id AS workspace_id").
		Joins("JOIN "+joinTable+" ON "+joinTable+"."+joinColumn+" = "+table+".id").
		Where(joinTable+".app_id IN ?", appIDs).
		Order(table + ".name, " + table + ".id").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if a.visibleIn(c, resource, r.WorkspaceID) {
			out[r.AppID] = append(out[r.AppID], r)
		}
	}
	return out, nil
}

// agentResponses builds the admin API responses of agents that redactAgent
// has already been applied to: an App it removed stays out. It runs a fixed
// number of queries, however many agents there are.
func (a *API) agentResponses(c *gin.Context, agents []models.AgentConfig) ([]agentResponse, error) {
	var appIDs []uint
	seen := map[uint]bool{}
	for i := range agents {
		if app := agents[i].App; app != nil && !seen[app.ID] {
			seen[app.ID] = true
			appIDs = append(appIDs, app.ID)
		}
	}
	llms, err := a.appResourceRows(c, &models.LLM{}, "llms", "llms", "app_llms", "llm_id", "vendor", appIDs)
	if err != nil {
		return nil, err
	}
	tools, err := a.appResourceRows(c, &models.Tool{}, "tools", "tools", "app_tools", "tool_id", "tool_type", appIDs)
	if err != nil {
		return nil, err
	}
	datasources, err := a.appResourceRows(c, &models.Datasource{}, "datasources", "datasources", "app_datasources", "datasource_id", "db_source_type", appIDs)
	if err != nil {
		return nil, err
	}

	out := make([]agentResponse, len(agents))
	for i := range agents {
		ag := &agents[i]
		out[i] = agentResponse{AgentConfig: ag, CreatedAt: ag.CreatedAt, UpdatedAt: ag.UpdatedAt}
		if ag.App == nil {
			continue
		}
		app := *ag.App
		app.Credential = models.Credential{} // never sent, even if a caller loaded it
		resp := &agentAppResponse{
			App:         &app,
			LLMs:        []agentLLMSummary{},
			Tools:       []agentToolSummary{},
			Datasources: []agentDatasourceSummary{},
		}
		for _, r := range llms[app.ID] {
			resp.LLMs = append(resp.LLMs, agentLLMSummary{ID: r.ID, Name: r.Name, Vendor: r.Kind})
		}
		for _, r := range tools[app.ID] {
			resp.Tools = append(resp.Tools, agentToolSummary{ID: r.ID, Name: r.Name, ToolType: r.Kind})
		}
		for _, r := range datasources[app.ID] {
			resp.Datasources = append(resp.Datasources, agentDatasourceSummary{ID: r.ID, Name: r.Name, DBSourceType: r.Kind})
		}
		out[i].App = resp
	}
	return out, nil
}

// writeAgent redacts an agent and answers with it. Off the admin API (portal
// and chat) the redacted model is the whole response.
func (a *API) writeAgent(c *gin.Context, status int, ag *models.AgentConfig) {
	a.redactAgent(c, ag)
	if !onAdminAPI(c) {
		c.JSON(status, gin.H{"data": ag})
		return
	}
	resp, err := a.agentResponses(c, []models.AgentConfig{*ag})
	if err != nil {
		agentResourcesFailed(c, err)
		return
	}
	c.JSON(status, gin.H{"data": resp[0]})
}

func agentResourcesFailed(c *gin.Context, err error) {
	slog.Error("Failed to load the resources of an agent's App", "error", err)
	simpleError(c, http.StatusInternalServerError, "Database error", "Failed to load the resources of the agent's App")
}
