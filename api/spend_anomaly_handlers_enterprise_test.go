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
	"github.com/TykTechnologies/midsommar/v2/services/licensing"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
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

func newSpendUser(t *testing.T, db *gorm.DB, email string) *models.User {
	t.Helper()
	u := models.NewUser()
	u.Email, u.Name, u.Password, u.EmailVerified = email, email, "hash", true
	require.NoError(t, u.Create(db))
	return u
}

// newSpendW1Reader is a user with a global role of spend-anomalies:read
// only (the resource is global), plus the Editor role scoped to W1.
func newSpendW1Reader(t *testing.T, f *wsB4Fixture) *models.User {
	t.Helper()
	db := f.api.service.DB
	wsReader := newSpendUser(t, db, "wsreader@tyk.io")
	rec := f.do("POST", "/api/v1/rbac/roles", map[string]any{"name": "spend-reader", "permissions": []string{"spend-anomalies:read"}}, f.owner)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var role struct{ Data RoleResponse }
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &role))
	f.bind(t, "user", wsReader.ID, uintFromString(t, role.Data.ID))
	require.NoError(t, db.Create(&models.RoleBinding{
		SubjectType: models.RoleBindingSubjectUser, SubjectID: wsReader.ID, RoleID: f.roles[models.SystemRoleEditor],
		ScopeType: rbac.ScopeTypeWorkspace, ScopeID: rbac.WorkspaceScopeID(f.w1),
	}).Error)
	return wsReader
}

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

	newUser := func(email string) *models.User { return newSpendUser(t, db, email) }
	wsReader := newSpendW1Reader(t, f)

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

// .111: an LLM anomaly sums traffic from every Workspace, so a reader
// scoped to W1 gets its contributors without the identifying dimensions
// (app, user, on_behalf_of, acting_agent) and contributors_redacted set,
// in the list and the detail. An App anomaly's contributors are the App's
// own traffic and stay whole for that reader; a global reader sees
// everything.
func TestSpendAnomalyContributorRedaction(t *testing.T) {
	withSpendAnomalies(t, true)
	f := setupWSB4(t)
	f.api.licensingService = spendLicense{valid: true}
	db := f.api.service.DB
	w := &spendAnomalyWorld{api: f.api, db: db}
	wsReader := newSpendW1Reader(t, f)

	all := []models.SpendAnomalyContributor{}
	for _, d := range []string{"model", "llm", "token_type", "interaction_type", "service_tier", "app", "user", "on_behalf_of", "acting_agent"} {
		all = append(all, models.SpendAnomalyContributor{Dimension: d, Value: d + "-value", Expected: 10000, Actual: 30000})
	}
	window := time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)
	app := models.App{Name: "W1 bot", UserID: f.owner.ID, WorkspaceID: f.w1}
	require.NoError(t, app.Create(db))
	appA := newSpendAnomaly(t, db, models.SpendScopeApp, app.ID, window, 1)
	llm := models.LLM{Name: "GPT"}
	require.NoError(t, db.Create(&llm).Error)
	llmA := newSpendAnomaly(t, db, models.SpendScopeLLM, llm.ID, window, 1)
	for _, id := range []uint{appA, llmA} {
		require.NoError(t, db.Model(&models.SpendAnomaly{ID: id}).Select("contributors").
			Updates(&models.SpendAnomaly{Contributors: all}).Error)
	}

	dims := func(cs []models.SpendAnomalyContributor) []string {
		out := []string{}
		for _, c := range cs {
			out = append(out, c.Dimension)
		}
		return out
	}
	allDims := dims(all)
	kept := []string{"model", "llm", "token_type", "interaction_type", "service_tier"}
	check := func(as *models.User, id uint, wantDims []string, redacted bool) {
		t.Helper()
		d := decodeSpendAnomalyDetail(t, w.do("GET", fmt.Sprintf("/api/v1/spend-anomalies/%d", id), nil, as))
		assert.ElementsMatch(t, wantDims, dims(d.Attributes.Contributors), "detail %d as %s", id, as.Email)
		assert.Equal(t, redacted, d.Attributes.ContributorsRedacted, "detail %d as %s", id, as.Email)
		for _, c := range d.Attributes.Contributors {
			assert.InDelta(t, 3.0, c.Actual, 1e-9, "amounts in currency units")
		}
		rec := w.do("GET", "/api/v1/spend-anomalies?all=true", nil, as)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var list SpendAnomalyListResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
		found := false
		for _, r := range list.Data {
			if r.ID == fmt.Sprint(id) {
				found = true
				assert.ElementsMatch(t, wantDims, dims(r.Attributes.Contributors), "list %d as %s", id, as.Email)
				assert.Equal(t, redacted, r.Attributes.ContributorsRedacted, "list %d as %s", id, as.Email)
			}
		}
		assert.True(t, found, "%d listed for %s", id, as.Email)
	}

	check(wsReader, llmA, kept, true)
	check(wsReader, appA, allDims, false)
	for _, global := range []*models.User{f.owner, f.viewer} {
		check(global, llmA, allDims, false)
		check(global, appA, allDims, false)
	}
}
