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
	assert.Equal(t, main, one.Data.CodingSession)
	assert.Equal(t, http.StatusNotFound, get(f.api.getCodingSession, analyticsOnly, 9999, "", nil))

	// The client's own session id needs permission to read the proxy logs.
	for _, s := range append(all.Data, one.Data.CodingSession) {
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

// The session's own page and the header of its trace read these from here.
func TestCodingSession_Governance(t *testing.T) {
	withEnterpriseBudgets(t)
	f := newWorkspaceFixture(t)
	app, user := codingSessionCalls(t, f, time.Now().UTC().Truncate(time.Second).Add(-time.Hour))
	unit := func(user uint, session string) (u models.WorkUnit) {
		require.NoError(t, f.db.First(&u, "app_id = ? AND user_id = ? AND external_key = ?", app.ID, user, session).Error)
		return u
	}
	main := unit(user.ID, "main")
	detail := func(id uint, resources ...string) CodingSessionDetail {
		t.Helper()
		perms := []authz.Permission{authz.Read("analytics")}
		for _, r := range resources {
			perms = append(perms, authz.Read(r))
		}
		g := authz.GlobalGrants(authz.NewSet(perms...))
		c, w := f.ctx(&g, "")
		c.Params = gin.Params{{Key: "id", Value: uintStr(id)}}
		f.api.getCodingSession(c)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out CodingSessionResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out.Data
	}
	get := func(id uint, resources ...string) CodingSessionGovernance { return detail(id, resources...).Governance }

	// No policy, no repository, no cap: lists, not null.
	assert.Equal(t, CodingSessionGovernance{
		AgentTypeSources: []string{"declared"}, VersionFlags: []models.AgentVersionFlag{},
		AgentTypeMismatches: []models.AgentTypeMismatch{models.AgentTypeMismatchUnexpected},
		Policies:            []CodingSessionPolicy{}, CallsWithoutPolicy: 3, Repositories: []string{},
	}, get(main.ID, "projects", "agent-types"))

	repository := models.VCSRepository{Type: "git", URL: "https://git.example.com/shop"}
	require.NoError(t, f.db.Create(&repository).Error)
	require.NoError(t, f.db.Create(&models.WorkUnitRepository{WorkUnitID: main.ID, RepositoryID: repository.ID, FirstSeenAt: main.StartedAt, LastSeenAt: main.StartedAt}).Error)
	require.NoError(t, f.db.Model(&models.LLMChatRecord{}).Where("request_id IN ?", []string{"req-0", "req-1"}).
		Updates(map[string]any{"agent_type_source": "token", "agent_version_flag": models.AgentVersionBelowMin,
			"managed_policy_id": "acme", "managed_policy_version": "3", "managed_policy_verification": "verified"}).Error)
	require.NoError(t, f.db.Create(&models.SessionCap{Scope: models.SessionCapProject, ScopeID: uintStr(*main.ProjectID), Amount: 5,
		BudgetExhaustion: models.BudgetExhaustion{Action: models.BudgetActionBlock}}).Error)

	got := get(main.ID, "projects", "agent-types")
	assert.Equal(t, []string{"token"}, got.AgentTypeSources, "without the sub-agent's")
	assert.Equal(t, []models.AgentVersionFlag{models.AgentVersionBelowMin}, got.VersionFlags)
	assert.Equal(t, []CodingSessionPolicy{{ID: "acme", Version: "3", Verification: "verified", Calls: 2}}, got.Policies)
	assert.EqualValues(t, 1, got.CallsWithoutPolicy)
	assert.Equal(t, []string{repository.URL}, got.Repositories)
	assert.Equal(t, &SessionCap{Amount: 5}, got.SessionCap)

	// The cap for autonomous sessions counts beside it, for those that say they are.
	autonomous := models.SessionCap{Scope: models.SessionCapProject, ScopeID: uintStr(*main.ProjectID), AutonomyClass: models.AutonomyAutonomous, Amount: 2,
		BudgetExhaustion: models.BudgetExhaustion{Action: models.BudgetActionBlock}}
	require.NoError(t, f.db.Create(&autonomous).Error)
	for _, c := range []struct {
		autonomy models.Autonomy
		amount   float64
		want     SessionCap
	}{
		{"", 2, SessionCap{Amount: 5}}, {models.AutonomyInteractive, 2, SessionCap{Amount: 5}}, {models.AutonomyUnknown, 2, SessionCap{Amount: 5}},
		{models.AutonomyAutonomous, 2, SessionCap{Amount: 2, AutonomyClass: "autonomous"}}, {models.AutonomyAutonomous, 8, SessionCap{Amount: 5}},
	} {
		require.NoError(t, f.db.Model(&models.LLMChatRecord{}).Where("session_id = ? AND identity_user_id = ?", "main", user.ID).
			UpdateColumn("autonomy", c.autonomy).Error)
		require.NoError(t, f.db.Model(&autonomous).UpdateColumn("amount", c.amount).Error)
		assert.Equal(t, &c.want, get(main.ID, "projects", "agent-types").SessionCap, "%q, %v for autonomous ones", c.autonomy, c.amount)
	}
	require.NoError(t, f.db.Delete(&autonomous).Error)

	// The cap needs both settings it can come from, whichever has one, and the
	// answer is the same without a cap. The rest needs neither.
	want := got
	want.SessionCap = nil
	for _, name := range []string{"with a cap", "without"} {
		for _, c := range []struct{ has, needs []string }{
			{nil, []string{"projects:read", "agent-types:read"}}, {[]string{"projects"}, []string{"agent-types:read"}}, {[]string{"agent-types"}, []string{"projects:read"}},
		} {
			want.SessionCapNeeds = c.needs
			assert.Equal(t, want, get(main.ID, c.has...), "%s %v", name, c.has)
		}
		nobody := get(unit(0, "main").ID)
		assert.Nil(t, nobody.SessionCap, "nobody known is not capped")
		assert.Empty(t, nobody.SessionCapNeeds)
		require.NoError(t, models.DeleteSessionCaps(f.db, models.SessionCapProject, uintStr(*main.ProjectID)))
	}
	got = get(main.ID, "projects", "agent-types")
	assert.Nil(t, got.SessionCap)
	assert.Empty(t, got.SessionCapNeeds)

	// What was used is not known any more once calls can be deleted.
	assert.Equal(t, UsageGaps{}, detail(main.ID).UsageGaps)
	day := models.UTCDay(main.StartedAt)
	require.NoError(t, f.db.Create(&models.UsageDailyState{Day: day.AddDate(0, 0, -1)}).Error)
	gaps := detail(main.ID).UsageGaps
	assert.False(t, gaps.Incomplete, "older calls")
	assert.True(t, day.Equal(*gaps.PurgedBefore), gaps.PurgedBefore)
	require.NoError(t, f.db.Create(&models.UsageDailyState{Day: day}).Error)
	assert.True(t, detail(main.ID).Incomplete)
}

// Who may read the caps of the session's project (GET /projects/{id}/session-caps)
// sees the session's, whichever way they hold that. Anyone else gets the same
// answer with and without a cap.
func TestCodingSession_CapPermissions(t *testing.T) {
	withEnterpriseBudgets(t)
	f := newWorkspaceFixture(t)
	f.api.service.Projects = &roleSpy{db: f.db}
	app, user := codingSessionCalls(t, f, time.Now().UTC().Truncate(time.Second).Add(-time.Hour))
	var unit models.WorkUnit
	require.NoError(t, f.db.First(&unit, "app_id = ? AND user_id = ? AND external_key = ?", app.ID, user.ID, "main").Error)
	projectID := *unit.ProjectID
	require.NoError(t, f.db.Model(&models.Project{}).Where("id = ?", projectID).UpdateColumn("workspace_id", f.w1).Error)
	other := &models.Project{Name: "Gemini", BudgetCode: "GEMINI", WorkspaceID: f.w1}
	require.NoError(t, f.db.Create(other).Error)

	always := []authz.Permission{authz.Read("analytics"), authz.Read("agent-types")}
	global := authz.GlobalGrants(authz.NewSet(always...))
	in := func(workspace uint) authz.Grants {
		return authz.Grants{Global: global.Global, Workspaces: map[uint]authz.Set{workspace: authz.NewSet(authz.Read("projects"))}}
	}
	callers := []struct {
		name   string
		grants authz.Grants
		roles  map[uint]string
		reads  bool
	}{
		{"projects read everywhere", authz.GlobalGrants(authz.NewSet(append(always, authz.Read("projects"))...)), nil, true},
		{"projects read in its Workspace", in(f.w1), nil, true},
		{"projects read in another Workspace", in(f.w2), nil, false},
		{"Coordinator of the project", global, map[uint]string{projectID: authz.ProjectCoordinator}, true},
		{"Lead of the project", global, map[uint]string{projectID: authz.ProjectLead}, true},
		{"Coordinator of another project", global, map[uint]string{other.ID: authz.ProjectCoordinator}, false},
		{"nothing", global, nil, false},
	}
	ask := func(i int, h gin.HandlerFunc, id uint, out any) int {
		c, w := f.ctx(&callers[i].grants, "")
		x, _ := authz.FromContext(c)
		x.WithProjectRoles(func() (map[uint]string, error) { return callers[i].roles, nil })
		c.Params = gin.Params{{Key: "id", Value: uintStr(id)}}
		h(c)
		if w.Code == http.StatusOK {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), out), w.Body.String())
		}
		return w.Code
	}
	for _, amount := range []float64{0, 5} { // no cap, then one
		if amount > 0 {
			require.NoError(t, f.db.Create(&models.SessionCap{Scope: models.SessionCapProject, ScopeID: uintStr(projectID), Amount: amount,
				BudgetExhaustion: models.BudgetExhaustion{Action: models.BudgetActionBlock}}).Error)
		}
		for i, c := range callers {
			name := fmt.Sprintf("%s, cap %v", c.name, amount)
			var caps SessionCapsResponse
			assert.Equal(t, c.reads, ask(i, f.api.getProjectSessionCaps, projectID, &caps) == http.StatusOK, "the project's own route: %s", name)
			var out CodingSessionResponse
			require.Equal(t, http.StatusOK, ask(i, f.api.getCodingSession, unit.ID, &out), name)
			got := out.Data.Governance
			if !c.reads {
				assert.Nil(t, got.SessionCap, name)
				assert.Equal(t, []string{"projects:read"}, got.SessionCapNeeds, name)
				continue
			}
			assert.Empty(t, got.SessionCapNeeds, name)
			if amount == 0 {
				assert.Nil(t, got.SessionCap, name)
			} else {
				assert.Equal(t, &SessionCap{Amount: amount}, got.SessionCap, name)
			}
		}
	}

	// The cap of a deleted project is gone, and nobody could read it.
	require.NoError(t, models.DeleteSessionCaps(f.db, models.SessionCapProject, uintStr(projectID)))
	require.NoError(t, f.db.Delete(&models.Project{}, projectID).Error)
	var out CodingSessionResponse
	require.Equal(t, http.StatusOK, ask(len(callers)-1, f.api.getCodingSession, unit.ID, &out))
	assert.Empty(t, out.Data.Governance.SessionCapNeeds)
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
