//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/TykTechnologies/midsommar/v2/services/licensing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// spendLicense answers only IsValid, the one method the Team scope gate
// reads.
type spendLicense struct {
	licensing.Service
	valid bool
}

func (l spendLicense) IsValid() bool { return l.valid }

// AC7, EC-35: who sees which anomaly, with Enterprise Teams and Workspaces.
// The owner and a global viewer see everything; a reader whose Apps read is
// scoped to W1 sees W1's App anomaly and the LLM's, not W2's App, the Team
// or the org; a Team owner sees the Team and its Apps, an App owner their
// App, a stranger nothing (404 on each).
func TestSpendAnomalyAccess(t *testing.T) {
	withSpendAnomalies(t, true)
	f := setupWSB4(t)
	f.api.licensingService = spendLicense{valid: true}
	db := f.api.service.DB
	w := &spendAnomalyWorld{api: f.api, db: db}

	newUser := func(email string) *models.User {
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = email, email, "hash", true
		require.NoError(t, u.Create(db))
		return u
	}
	// A global role with spend-anomalies:read only (the resource is
	// global), plus the Editor role scoped to W1.
	wsReader := newUser("wsreader@tyk.io")
	rec := f.do("POST", "/api/v1/rbac/roles", map[string]any{"name": "spend-reader", "permissions": []string{"spend-anomalies:read"}}, f.owner)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var role struct{ Data RoleResponse }
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &role))
	f.bind(t, "user", wsReader.ID, uintFromString(t, role.Data.ID))
	require.NoError(t, db.Create(&models.RoleBinding{
		SubjectType: models.RoleBindingSubjectUser, SubjectID: wsReader.ID, RoleID: f.roles[models.SystemRoleEditor],
		ScopeType: rbac.ScopeTypeWorkspace, ScopeID: rbac.WorkspaceScopeID(f.w1),
	}).Error)

	teamOwner, appOwner, stranger := newUser("teamowner@tyk.io"), newUser("appowner@tyk.io"), newUser("stranger@tyk.io")
	team := models.Group{Name: "Data team"}
	require.NoError(t, db.Create(&team).Error)
	require.NoError(t, db.Exec("INSERT INTO group_owners (group_id, user_id) VALUES (?, ?)", team.ID, teamOwner.ID).Error)
	newApp := func(name string, owner uint, ws uint, teamID *uint) uint {
		a := models.App{Name: name, UserID: owner, WorkspaceID: ws, TeamID: teamID}
		require.NoError(t, a.Create(db))
		return a.ID
	}
	window := time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)
	inW1 := newSpendAnomaly(t, db, models.SpendScopeApp, newApp("W1 bot", appOwner.ID, f.w1, nil), window, 1)
	inW2 := newSpendAnomaly(t, db, models.SpendScopeApp, newApp("W2 bot", f.owner.ID, f.w2, &team.ID), window, 1)
	llm := models.LLM{Name: "GPT"}
	require.NoError(t, db.Create(&llm).Error)
	llmA := newSpendAnomaly(t, db, models.SpendScopeLLM, llm.ID, window, 1)
	teamA := newSpendAnomaly(t, db, models.SpendScopeTeam, team.ID, window, 1)
	orgA := newSpendAnomaly(t, db, models.SpendScopeOrg, 0, window, 1)
	all := []uint{inW1, inW2, llmA, teamA, orgA}

	visible := func(prefix string, as *models.User) []uint {
		ids := spendAnomalyIDs(t, w.do("GET", prefix+"/spend-anomalies?all=true", nil, as))
		var got []uint
		for _, id := range all {
			code := w.do("GET", fmt.Sprintf("%s/spend-anomalies/%d", prefix, id), nil, as).Code
			require.Contains(t, []int{http.StatusOK, http.StatusNotFound}, code)
			if code == http.StatusOK {
				got = append(got, id)
			}
		}
		assert.ElementsMatch(t, got, ids, "list and detail agree for %s", as.Email)
		return got
	}

	assert.ElementsMatch(t, all, visible("/api/v1", f.owner))
	assert.ElementsMatch(t, all, visible("/api/v1", f.viewer))
	assert.ElementsMatch(t, []uint{inW1, llmA}, visible("/api/v1", wsReader))
	assert.Equal(t, http.StatusForbidden, w.do("GET", "/api/v1/spend-anomalies", nil, stranger).Code)

	assert.ElementsMatch(t, []uint{inW2, teamA}, visible("/common", teamOwner))
	assert.ElementsMatch(t, []uint{inW1}, visible("/common", appOwner))
	assert.Empty(t, visible("/common", stranger))
	assert.Equal(t, http.StatusOK, w.do("POST", fmt.Sprintf("/common/spend-anomalies/%d/acknowledge", teamA), nil, teamOwner).Code)
	assert.Equal(t, http.StatusNotFound, w.do("POST", fmt.Sprintf("/common/spend-anomalies/%d/acknowledge", inW1), nil, teamOwner).Code)

	// The Team scope filter is accepted with Enterprise Teams licensed, and
	// Team anomalies vanish when the license lapses (EC-33).
	assert.Equal(t, []uint{teamA}, spendAnomalyIDs(t, w.do("GET", "/api/v1/spend-anomalies?scope_type=team", nil, f.owner)))
	f.api.licensingService = spendLicense{valid: false}
	assert.Equal(t, http.StatusBadRequest, w.do("GET", "/api/v1/spend-anomalies?scope_type=team", nil, f.owner).Code)
	assert.Equal(t, http.StatusNotFound, w.do("GET", fmt.Sprintf("/api/v1/spend-anomalies/%d", teamA), nil, f.owner).Code)
	assert.ElementsMatch(t, []uint{inW2}, visible("/common", teamOwner))
}
