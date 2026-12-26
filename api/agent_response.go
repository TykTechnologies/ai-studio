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
	AppID uint
	ID    uint
	Name  string
	Kind  string
}

// appResourceKind says where the resources of one kind and their links to
// Apps are stored. Resource is both the permission resource and the table.
type appResourceKind struct {
	Model      interface{}
	Resource   string
	JoinTable  string
	JoinColumn string
	KindColumn string
}

var (
	appLLMs        = appResourceKind{Model: &models.LLM{}, Resource: "llms", JoinTable: "app_llms", JoinColumn: "llm_id", KindColumn: "vendor"}
	appTools       = appResourceKind{Model: &models.Tool{}, Resource: "tools", JoinTable: "app_tools", JoinColumn: "tool_id", KindColumn: "tool_type"}
	appDatasources = appResourceKind{Model: &models.Datasource{}, Resource: "datasources", JoinTable: "app_datasources", JoinColumn: "datasource_id", KindColumn: "db_source_type"}
)

// appResourceRows reads the resources of one kind that the Apps use, by App
// id, in one query. Only the columns of appResourceRow are read, so no
// credential leaves the database.
//
// LLMs, tools and datasources are read-global (D4): read held in any
// Workspace shows them all, and without it none are shown.
func (a *API) appResourceRows(c *gin.Context, k appResourceKind, appIDs []uint) (map[uint][]appResourceRow, error) {
	out := map[uint][]appResourceRow{}
	if len(appIDs) == 0 || !a.holdsAnywhere(c, authz.Read(k.Resource)) {
		return out, nil
	}
	t, j := k.Resource, k.JoinTable
	var rows []appResourceRow
	err := a.service.DB.Model(k.Model).
		Select(j+".app_id AS app_id, "+t+".id AS id, "+t+".name AS name, "+t+"."+k.KindColumn+" AS kind").
		Joins("JOIN "+j+" ON "+j+"."+k.JoinColumn+" = "+t+".id").
		Where(j+".app_id IN ?", appIDs).
		Order(t + ".name, " + t + ".id").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.AppID] = append(out[r.AppID], r)
	}
	return out, nil
}

// agentResponses builds the admin API responses of agents that redactAgent
// has already been applied to. An App the caller may not see is left out. It
// runs a fixed number of queries, however many agents there are.
//
// On an error the responses are returned too, with null for the App's lists.
func (a *API) agentResponses(c *gin.Context, agents []models.AgentConfig) ([]agentResponse, error) {
	out := make([]agentResponse, len(agents))
	var appIDs []uint
	seen := map[uint]bool{}
	for i := range agents {
		ag := &agents[i]
		out[i] = agentResponse{AgentConfig: ag, CreatedAt: ag.CreatedAt, UpdatedAt: ag.UpdatedAt}
		if ag.App == nil || !a.visibleIn(c, "apps", ag.App.WorkspaceID) {
			continue
		}
		app := *ag.App
		app.Credential = models.Credential{} // sent empty, even if a caller loaded it
		out[i].App = &agentAppResponse{App: &app}
		if !seen[app.ID] {
			seen[app.ID] = true
			appIDs = append(appIDs, app.ID)
		}
	}

	llms, err := a.appResourceRows(c, appLLMs, appIDs)
	if err != nil {
		return out, err
	}
	tools, err := a.appResourceRows(c, appTools, appIDs)
	if err != nil {
		return out, err
	}
	datasources, err := a.appResourceRows(c, appDatasources, appIDs)
	if err != nil {
		return out, err
	}

	for i := range out {
		app := out[i].App
		if app == nil {
			continue
		}
		app.LLMs, app.Tools, app.Datasources = []agentLLMSummary{}, []agentToolSummary{}, []agentDatasourceSummary{}
		for _, r := range llms[app.ID] {
			app.LLMs = append(app.LLMs, agentLLMSummary{ID: r.ID, Name: r.Name, Vendor: r.Kind})
		}
		for _, r := range tools[app.ID] {
			app.Tools = append(app.Tools, agentToolSummary{ID: r.ID, Name: r.Name, ToolType: r.Kind})
		}
		for _, r := range datasources[app.ID] {
			app.Datasources = append(app.Datasources, agentDatasourceSummary{ID: r.ID, Name: r.Name, DBSourceType: r.Kind})
		}
	}
	return out, nil
}

// writeAgent redacts an agent and answers with it. Off the admin API (portal
// and chat) the redacted model is the whole response. saved is set after a
// create or update: the agent is stored then, so failing to load the App's
// resources must not make the request look failed (a retried create would hit
// the unique slug), and their lists are null instead.
func (a *API) writeAgent(c *gin.Context, status int, ag *models.AgentConfig, saved bool) {
	a.redactAgent(c, ag)
	if !onAdminAPI(c) {
		c.JSON(status, gin.H{"data": ag})
		return
	}
	resp, err := a.agentResponses(c, []models.AgentConfig{*ag})
	if err != nil {
		if !saved {
			agentResourcesFailed(c, err)
			return
		}
		slog.Error("Agent saved, but the resources of its App could not be loaded", "agent_id", ag.ID, "error", err)
	}
	c.JSON(status, gin.H{"data": resp[0]})
}

func agentResourcesFailed(c *gin.Context, err error) {
	slog.Error("Failed to load the resources of an agent's App", "error", err)
	simpleError(c, http.StatusInternalServerError, "Database error", "Failed to load the resources of the agent's App")
}
