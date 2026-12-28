package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GET /apps filters agent Apps by status, type, minimum assurance, user and
// project, and sorts by the agent columns with id breaking ties, so the
// Agents view can page a project's agents grouped by type.
func TestListAppsAgentFilters(t *testing.T) {
	api, db := setupTestAPI(t)
	alice := &models.User{Email: "alice-agents@example.com", Name: "Alice", IsAdmin: true, EmailVerified: true}
	require.NoError(t, alice.Create(db))
	bob := &models.User{Email: "bob-agents@example.com", Name: "Bob", EmailVerified: true}
	require.NoError(t, bob.Create(db))
	p1 := &models.Project{Name: "P1", BudgetCode: "AGL-1"}
	p2 := &models.Project{Name: "P2", BudgetCode: "AGL-2"}
	require.NoError(t, db.Create(p1).Error)
	require.NoError(t, db.Create(p2).Error)

	agent := func(name string, user uint, project *uint, agentType, assurance string) *models.App {
		a := &models.App{Name: name, UserID: user, Kind: models.AppKindAgent, AgentType: agentType, MinAssurance: assurance, ProjectID: project}
		require.NoError(t, a.Create(db))
		require.NoError(t, a.ActivateCredential(db))
		return a
	}
	agent("coder-1", alice.ID, &p1.ID, "coding", "jwt")
	agent("coder-2", bob.ID, &p1.ID, "coding", "")
	agent("support-1", alice.ID, &p1.ID, "support", "delegated")
	suspended := agent("coder-3", alice.ID, &p2.ID, "coding", "jwt")
	agent("loose", bob.ID, nil, "support", "")
	require.NoError(t, models.SetAgentStatus(db, suspended.ID, models.AgentStatusSuspended))
	require.NoError(t, db.Create(&models.App{Name: "plain", UserID: alice.ID}).Error)

	list := func(query string) []string {
		w := performRequest(api.router, "GET", "/api/v1/apps?kind=agent&"+query, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body struct {
			Data []struct {
				Attributes struct {
					Name string `json:"name"`
				} `json:"attributes"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		out := []string{}
		for _, a := range body.Data {
			out = append(out, a.Attributes.Name)
		}
		return out
	}

	assert.Equal(t, []string{"coder-3"}, list("all=true&agent_status=suspended"))
	assert.Equal(t, []string{"coder-1", "coder-2", "loose", "support-1"}, list("all=true&agent_status=active&sort=name"))
	assert.Equal(t, []string{"coder-1", "coder-2", "coder-3"}, list("all=true&agent_type=coding&sort=name"))
	assert.Equal(t, []string{"coder-1", "coder-3"}, list("all=true&min_assurance=jwt&sort=name"))
	assert.Equal(t, []string{"coder-2", "loose"}, list("all=true&user_id="+uitoa(bob.ID)+"&sort=name"))
	assert.Equal(t, []string{"coder-1", "coder-2", "support-1"}, list("all=true&project_id="+uitoa(p1.ID)+"&sort=name"))
	assert.Equal(t, []string{"coder-1"}, list("all=true&project_id="+uitoa(p1.ID)+"&agent_type=coding&user_id="+uitoa(alice.ID)))

	// Sorted by agent type, a project's agents come grouped, and pages of
	// tied rows neither repeat nor skip one.
	var paged []string
	for page := 1; page <= 3; page++ {
		paged = append(paged, list("page_size=2&page="+uitoa(uint(page))+"&sort=agent_type")...)
	}
	assert.Equal(t, []string{"coder-1", "coder-2", "coder-3", "support-1", "loose"}, paged)
	assert.Equal(t, []string{"support-1", "loose", "coder-1", "coder-2", "coder-3"}, list("all=true&sort=-agent_type"))
	assert.Len(t, list("all=true&sort=project_id"), 5)
	assert.Len(t, list("all=true&sort=-agent_status"), 5)
	assert.Len(t, list("all=true&sort=min_assurance"), 5)

	for _, q := range []string{
		"agent_status=paused", "agent_status=", "agent_type=", "min_assurance=high", "min_assurance=",
		"user_id=x", "user_id=0", "user_id=-1", "project_id=1.5", "project_id=",
	} {
		w := performRequest(api.router, "GET", "/api/v1/apps?"+q, nil)
		assert.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", q, w.Body.String())
	}
}

func uitoa(n uint) string { return strconv.FormatUint(uint64(n), 10) }
