package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
)

const usageRepository = "https://github.com/acme/shop"

// repositoryCalls gives the calls of codingSessionCalls repositories: the first
// call one, and the others another.
func repositoryCalls(t *testing.T, f *workspaceFixture, at time.Time) (app *models.App) {
	t.Helper()
	app, _ = codingSessionCalls(t, f, at)
	one, two := &models.VCSRepository{Type: "git", URL: usageRepository}, &models.VCSRepository{Type: "git", URL: usageRepository + "2"}
	require.NoError(t, f.db.Create(one).Error)
	require.NoError(t, f.db.Create(two).Error)
	require.NoError(t, f.db.Exec("UPDATE llm_chat_records SET vcs_repository_id = ?, vcs_revision = 'a1'", two.ID).Error)
	require.NoError(t, f.db.Exec("UPDATE llm_chat_records SET vcs_repository_id = ? WHERE request_id = 'req-0'", one.ID).Error)
	return app
}

func TestSessionUsage(t *testing.T) {
	f := newWorkspaceFixture(t)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	app := repositoryCalls(t, f, at)
	analyticsOnly := authz.GlobalGrants(authz.NewSet(authz.Read("analytics")))
	withLogs := authz.GlobalGrants(authz.NewSet(authz.Read("analytics"), authz.Read("proxy-logs")))
	ask := func(g authz.Grants, query string) (int, string, SessionUsageLookup) {
		t.Helper()
		c, w := f.ctx(&g, query)
		f.api.getSessionUsage(c)
		var out SessionUsageResponse
		if w.Code == http.StatusOK {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		}
		return w.Code, w.Body.String(), out.Data
	}
	get := func(g authz.Grants, query string) SessionUsageLookup {
		t.Helper()
		code, body, out := ask(g, query)
		require.Equal(t, http.StatusOK, code, body)
		return out
	}
	unit := func(session string, known bool) uint {
		t.Helper()
		var u models.WorkUnit
		q := f.db.Where("external_key = ? AND user_id <> 0", session)
		if !known {
			q = f.db.Where("external_key = ? AND user_id = 0", session)
		}
		require.NoError(t, q.First(&u).Error)
		return u.ID
	}
	main, sub, nobody := unit("main", true), unit("sub", true), unit("main", false)

	// As the session view has it.
	c, w := f.ctx(&analyticsOnly, "")
	c.Params = gin.Params{{Key: "id", Value: uintStr(main)}}
	f.api.getCodingSession(c)
	var view CodingSessionResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view))
	require.EqualValues(t, 3, view.Data.Usage[0].Calls)
	byID := get(analyticsOnly, "coding_session_id="+uintStr(main))
	assert.Equal(t, SessionUsageLookup{Usage: view.Data.Usage, CodingSessionIDs: []uint{main}}, byID)

	// Two users' sessions have the id.
	byKey := get(withLogs, "session_id=main&app_id="+uintStr(app.ID))
	assert.ElementsMatch(t, []uint{main, nobody}, byKey.CodingSessionIDs)
	require.Len(t, byKey.Usage, 1)
	assert.EqualValues(t, 4, byKey.Usage[0].Calls)
	assert.InDelta(t, 2, byKey.Usage[0].Cost, 1e-9)

	one := get(analyticsOnly, "repository="+url.QueryEscape("https://ci:x@GitHub.com/acme/shop.git")+"&revision=a1")
	assert.Equal(t, []uint{main}, one.CodingSessionIDs)
	assert.EqualValues(t, 1, one.Usage[0].Calls)
	two := get(analyticsOnly, "repository="+usageRepository+"2")
	assert.ElementsMatch(t, []uint{main, sub, nobody}, two.CodingSessionIDs)
	assert.EqualValues(t, 3, two.Usage[0].Calls)
	assert.Equal(t, SessionUsageLookup{Usage: []CodingSessionUsage{}, CodingSessionIDs: []uint{}}, get(analyticsOnly, "repository="+usageRepository+"&revision="), "each named one")

	for _, query := range []string{"", "coding_session_id=x", "coding_session_id=1&repository=" + usageRepository, "revision=a1", "app_id=1", "session_id=main&revision=a",
		"coding_session_id=1&app_id=1", "session_id=main&app_id=x", "repository=/home/ann/shop", "repository=" + usageRepository + "&revision=a%0Ab"} {
		code, body, _ := ask(withLogs, query)
		assert.Equal(t, http.StatusBadRequest, code, "%s: %s", query, body)
	}
	code, body, _ := ask(analyticsOnly, "repository="+url.QueryEscape("https://ci:1/s3cretZQ@github.com/acme/shop"))
	assert.Equal(t, http.StatusBadRequest, code)
	assert.NotContains(t, body, "s3cretZQ")
	code, _, _ = ask(analyticsOnly, "session_id=main")
	assert.Equal(t, http.StatusForbidden, code)
	for _, query := range []string{"session_id=nope", "session_id=main&app_id=9999", "coding_session_id=9999"} {
		code, _, _ = ask(withLogs, query)
		assert.Equal(t, http.StatusNotFound, code, query)
	}

	// The calls are deleted: that is not zero cost.
	tomorrow := models.UTCDay(at).AddDate(0, 0, 1)
	require.NoError(t, f.db.Create(&models.UsageDailyState{Day: models.UTCDay(at), SealedAt: at}).Error)
	require.NoError(t, f.db.Exec("INSERT INTO repository_usage_daily (day, repository_id, currency, requests, cost) SELECT ?, vcs_repository_id, 'USD', COUNT(*), SUM(cost) FROM llm_chat_records GROUP BY 2",
		models.UTCDay(at)).Error)
	require.NoError(t, f.db.Unscoped().Where("1 = 1").Delete(&models.LLMChatRecord{}).Error)
	for _, query := range []string{"coding_session_id=" + uintStr(main), "session_id=main", "repository=" + usageRepository + "&revision=a1"} {
		purged := get(withLogs, query)
		assert.Empty(t, purged.Usage, query)
		assert.True(t, purged.Incomplete, query)
		require.NotNil(t, purged.PurgedBefore, query)
		assert.True(t, tomorrow.Equal(*purged.PurgedBefore), query)
	}
	assert.False(t, get(withLogs, "repository="+usageRepository+"3").Incomplete, "never seen")
	require.NoError(t, f.db.Create(&models.RepositoryUsageDaily{Day: models.UTCDay(at), RepositoryID: models.OtherRepositories, Currency: "USD"}).Error)
	assert.True(t, get(withLogs, "repository="+usageRepository+"3").Incomplete, "it can be one of the others")

	// Only a sub-agent's call is deleted.
	require.NoError(t, f.db.Exec("UPDATE work_units SET started_at = ? WHERE id <> ?", tomorrow.Add(time.Hour), sub).Error)
	assert.True(t, get(analyticsOnly, "coding_session_id="+uintStr(main)).Incomplete)
	assert.False(t, get(analyticsOnly, "coding_session_id="+uintStr(nobody)).Incomplete)
}

func TestRepositoryUsage(t *testing.T) {
	f := newWorkspaceFixture(t)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	repositoryCalls(t, f, at)
	analyticsOnly := authz.GlobalGrants(authz.NewSet(authz.Read("analytics")))
	ask := func(query string) (code int, out RepositoryUsageReport) {
		t.Helper()
		c, w := f.ctx(&analyticsOnly, query)
		f.api.getRepositoryUsage(c)
		if w.Code == http.StatusOK {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		}
		return w.Code, out
	}
	require.NoError(t, f.db.Create(&models.UsageDailyState{Day: models.UTCDay(at).AddDate(0, 0, -2), SealedAt: at}).Error)
	require.NoError(t, f.db.Create(&models.RepositoryUsageDaily{Day: models.UTCDay(at).AddDate(0, 0, -2), RepositoryID: models.OtherRepositories, Currency: "USD", Requests: 9, Cost: 1000}).Error)
	date := func(days int) string { return at.AddDate(0, 0, days).Format(time.DateOnly) }

	code, out := ask("start_date=" + date(-3) + "&end_date=" + date(1))
	require.Equal(t, http.StatusOK, code)
	one, two := usageRepository, usageRepository+"2"
	assert.Equal(t, RepositoryUsageReport{Rows: []RepositoryUsageRow{
		{Repository: &two, Currency: "USD", Requests: 3, TotalTokens: 21, Cost: 1.5},
		{Repository: &one, Currency: "USD", Requests: 1, TotalTokens: 7, Cost: 0.5},
		{Other: true, Currency: "USD", Requests: 9, Cost: 0.1},
	}}, out)
	code, out = ask("start_date=" + date(-30) + "&end_date=" + date(-20))
	assert.Equal(t, http.StatusOK, code)
	assert.NotNil(t, out.Rows, "a list, not null")
	assert.Empty(t, out.Rows)
	for _, query := range []string{"", "start_date=x&end_date=" + date(0), "start_date=" + date(0) + "&end_date=" + date(-1)} {
		code, _ = ask(query)
		assert.Equal(t, http.StatusBadRequest, code, query)
	}
}
