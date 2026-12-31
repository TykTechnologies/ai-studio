package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
)

// codingSessionCalls stores calls of one App: two of a user's session, one of
// the sub-agent session it started, and one of nobody known.
func codingSessionCalls(t *testing.T, f *workspaceFixture, at time.Time) (app *models.App, user *models.User) {
	t.Helper()
	require.NoError(t, analytics.Migrate(f.db))
	credential := &models.Credential{KeyID: "coders", Secret: "coders"}
	require.NoError(t, f.db.Create(credential).Error)
	app = &models.App{Name: "coders", WorkspaceID: f.w1, CredentialID: credential.ID}
	require.NoError(t, f.db.Create(app).Error)
	user = &models.User{Name: "Dev", Email: "dev@example.com"}
	require.NoError(t, f.db.Create(user).Error)
	project := &models.Project{Name: "Apollo", BudgetCode: "APOLLO"}
	require.NoError(t, f.db.Create(project).Error)
	var batch models.SessionBatch
	for i, c := range []struct {
		session, parent string
		user            uint
	}{{"main", "", user.ID}, {"main", "", user.ID}, {"sub", "main", user.ID}, {"main", "", 0}} {
		rec := &models.LLMChatRecord{AppID: app.ID, UserID: 99, Name: "m", Vendor: "anthropic", Cost: 5000, Currency: "USD", TotalTokens: 7, TotalTimeMS: i * 100,
			TimeStamp: at.Add(time.Duration(i) * time.Minute), ProjectID: &project.ID, RequestID: fmt.Sprint("req-", i),
			AnalyticsIdentity: models.AnalyticsIdentity{SessionID: c.session, AgentTypeID: "acme-bot", AgentTypeSource: string(authidentity.AgentTypeDeclared)},
			AgentCall:         models.AgentCall{ParentSessionID: c.parent, TurnID: "t1", AgentTypeMismatch: models.AgentTypeMismatchUnexpected}}
		if c.user != 0 {
			rec.IdentityUserID = &c.user
		}
		require.NoError(t, f.db.Create(rec).Error)
		batch.Add(rec)
	}
	require.NoError(t, batch.Record(f.db))
	return app, user
}

func TestCodingSessions(t *testing.T) {
	f := newWorkspaceFixture(t)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	app, user := codingSessionCalls(t, f, at)
	analyticsOnly := authz.GlobalGrants(authz.NewSet(authz.Read("analytics")))
	withLogs := authz.GlobalGrants(authz.NewSet(authz.Read("analytics"), authz.Read("proxy-logs")))
	dates := "start_date=" + at.AddDate(0, 0, -1).Format("2006-01-02") + "&end_date=" + at.AddDate(0, 0, 1).Format("2006-01-02")
	get := func(h gin.HandlerFunc, g authz.Grants, id uint, query string, out any) int {
		c, w := f.ctx(&g, query)
		c.Params = gin.Params{{Key: "id", Value: uintStr(id)}}
		h(c)
		if w.Code == http.StatusOK {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), out), w.Body.String())
		}
		return w.Code
	}
	listAs := func(g authz.Grants, query string) CodingSessionList {
		var out CodingSessionList
		require.Equal(t, http.StatusOK, get(f.api.listCodingSessions, g, 0, dates+query, &out))
		return out
	}
	list := func(query string) CodingSessionList { return listAs(analyticsOnly, query) }

	all := list("")
	require.Len(t, all.Data, 3)
	assert.Equal(t, CodingSessionPageMeta{TotalCount: 3, Page: 1, PageSize: 25}, all.Meta)
	nobody, sub, main := all.Data[0], all.Data[1], all.Data[2]
	assert.Nil(t, nobody.UserID, "no known user, and not the App owner")
	assert.Empty(t, nobody.UserName)
	assert.Equal(t, user.ID, *main.UserID)
	assert.Equal(t, "Dev", main.UserName)
	assert.Equal(t, "coders", main.AppName)
	assert.Equal(t, "Apollo", main.ProjectName)
	assert.Equal(t, "acme_bot", main.AgentType, "as the catalog lists it")
	assert.Equal(t, main.ID, *sub.ParentID)
	require.Len(t, main.Usage, 1)
	assert.EqualValues(t, 3, main.Usage[0].Calls, "with the sub-agent's")
	assert.InDelta(t, 1.5, main.Usage[0].Cost, 1e-9)
	assert.EqualValues(t, 1, *main.Turns)
	assert.EqualValues(t, 1, nobody.Usage[0].Calls)

	for query, want := range map[string]int64{
		"&agent_type_id=acme_bot": 3, "&agent_type_id=codex": 0, "&user_id=0": 1, "&user_id=" + uintStr(user.ID): 2,
		"&app_id=" + uintStr(app.ID): 3, "&app_id=9999": 0, "&project_id=9999": 0,
	} {
		assert.Equal(t, want, list(query).Meta.TotalCount, query)
	}
	assert.EqualValues(t, 2, listAs(withLogs, "&session_id=main").Meta.TotalCount)
	assert.Equal(t, http.StatusForbidden, get(f.api.listCodingSessions, analyticsOnly, 0, dates+"&session_id=main", nil))
	for _, query := range []string{"&agent_type_id=a%20b", "&user_id=x", "&app_id=x", "&project_id=x", "&page=0", "&page_size=101"} {
		assert.Equal(t, http.StatusBadRequest, get(f.api.listCodingSessions, analyticsOnly, 0, dates+query, nil), query)
	}

	var one CodingSessionResponse
	require.Equal(t, http.StatusOK, get(f.api.getCodingSession, analyticsOnly, main.ID, "", &one))
	assert.Equal(t, main, one.Data)
	assert.Equal(t, http.StatusNotFound, get(f.api.getCodingSession, analyticsOnly, 9999, "", nil))

	// The client's own session id needs permission to read the proxy logs.
	for _, s := range append(all.Data, one.Data) {
		assert.Empty(t, s.SessionID)
	}
	var ids []string
	for _, s := range listAs(withLogs, "").Data {
		ids = append(ids, s.SessionID)
	}
	assert.Equal(t, []string{"main", "sub", "main"}, ids)
	require.Equal(t, http.StatusOK, get(f.api.getCodingSession, withLogs, main.ID, "", &one))
	assert.Equal(t, "main", one.Data.SessionID)

	assert.Equal(t, http.StatusNotFound, get(f.api.listCodingSessionCalls, analyticsOnly, 9999, "", nil))

	var calls CodingSessionCallList
	require.Equal(t, http.StatusOK, get(f.api.listCodingSessionCalls, withLogs, main.ID, "", &calls))
	require.Len(t, calls.Data, 3)
	assert.Equal(t, "req-0", calls.Data[0].RequestID)
	assert.Nil(t, calls.Data[0].DurationMS, "not measured")
	assert.Equal(t, 100, *calls.Data[1].DurationMS)
	assert.Equal(t, sub.ID, calls.Data[2].CodingSessionID)

	// Only analytics: figures, nothing that leads to a call's content.
	calls = CodingSessionCallList{}
	require.Equal(t, http.StatusOK, get(f.api.listCodingSessionCalls, analyticsOnly, main.ID, "", &calls))
	require.Len(t, calls.Data, 3)
	for _, c := range calls.Data {
		assert.Empty(t, c.RequestID)
		assert.InDelta(t, 0.5, c.Cost, 1e-9)
		assert.Equal(t, models.AgentTypeMismatchUnexpected, c.AgentTypeMismatch)
		assert.Equal(t, "declared", c.AgentTypeSource, "how sure the type is")
	}
}

func TestProxyLogFilters(t *testing.T) {
	api, db := setupTestAPI(t)
	require.NoError(t, analytics.Migrate(db))
	at := time.Now().UTC().Add(-time.Hour)
	for _, session := range []string{"a", "b"} {
		require.NoError(t, db.Create(&models.ProxyLog{AppID: 7, LLMID: 4, TimeStamp: at, RequestID: "req-" + session, AnalyticsIdentity: models.AnalyticsIdentity{
			SessionID: session, AgentTypeID: "acme-bot", AgentTypeSource: string(authidentity.AgentTypeDeclared), IdentityContractVersion: "1"}}).Error)
	}
	require.NoError(t, db.Create(&models.LLMChatRecord{AppID: 7, LLMID: 4, TimeStamp: at, RequestID: "req-b",
		AgentCall: models.AgentCall{AgentVersionFlag: models.AgentVersionBelowMin, AgentTypeMismatch: models.AgentTypeMismatchUnexpected, ManagedPolicyChecksum: "sha256:4be1"}}).Error)
	dates := "&start_date=" + at.Format("2006-01-02") + "&end_date=" + at.AddDate(0, 0, 1).Format("2006-01-02")
	for _, path := range []string{"proxy-logs-for-app?app_id=7", "proxy-logs-for-llm?llm_id=4"} {
		for query, want := range map[string]int64{"": 2, "&agent_type_id=acme_bot&session_id=a": 1, "&agent_type_source=token": 0,
			"&agent_version_flagged=true": 1, "&agent_version_flagged=true&session_id=a": 0, "&agent_version_flagged=false": 2,
			"&agent_type_mismatch=true": 1, "&agent_type_mismatch=true&session_id=a": 0, "&agent_type_mismatch=false": 2} {
			w := performRequest(api.router, http.MethodGet, "/api/v1/analytics/"+path+dates+query, nil)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var out models.PaginatedProxyLogs
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
			assert.Equal(t, want, out.Meta.TotalCount, path+query)
			for _, l := range out.Data {
				var flag models.AgentVersionFlag
				var mismatch models.AgentTypeMismatch
				var checksum string
				if l.Attributes.RequestID == "req-b" {
					flag, mismatch, checksum = models.AgentVersionBelowMin, models.AgentTypeMismatchUnexpected, "sha256:4be1"
				}
				assert.Equal(t, flag, l.Attributes.AgentVersionFlag, path+query)
				assert.Equal(t, mismatch, l.Attributes.AgentTypeMismatch, path+query)
				require.NotNil(t, l.Attributes.Identity)
				assert.Equal(t, checksum, l.Attributes.Identity.ManagedPolicyChecksum, path+query)
			}
		}
		for _, bad := range []string{"&agent_type_source=x", "&agent_version_flagged=x", "&agent_type_mismatch=x"} {
			w := performRequest(api.router, http.MethodGet, "/api/v1/analytics/"+path+dates+bad, nil)
			assert.Equal(t, http.StatusBadRequest, w.Code, bad)
		}
	}
}
