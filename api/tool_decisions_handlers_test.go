package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
)

type decisionPage struct {
	Data []struct {
		ID         string `json:"decision_id"`
		ToolCallID string `json:"tool_call_id"`
		TurnID     string `json:"turn_id"`
		UserName   string `json:"user_name"`
		UserEmail  string `json:"user_email"`
	}
	NextCursor *string `json:"next_cursor"`
}

func (p decisionPage) ids() string {
	var out string
	for _, d := range p.Data {
		out += d.ID[:1]
	}
	return out
}

func TestToolDecisionsAPI(t *testing.T) {
	withDeviceGrant(t, true)
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, d := range []models.ToolDecision{
		{DecisionID: "a-00000000000000", DecidedAt: now, UserID: f.member.ID, Outcome: "deny", PackID: "eng", RuleID: "rm", ToolCallID: "toolu_1", TurnID: "turn-1"},
		{DecisionID: "b-00000000000000", DecidedAt: now.Add(-time.Minute), UserID: f.member.ID, SessionID: "s", Gap: "not_evaluable"},
		{DecisionID: "c-00000000000000", DecidedAt: now.Add(-2 * time.Minute), UserID: f.admin.ID, AgentType: models.AgentTypeCodex, Outcome: "ask"},
		{DecisionID: "d-00000000000000", DecidedAt: now.Add(-3 * 24 * time.Hour), UserID: 99999, Outcome: "allow"},
	} {
		d.ReceivedAt, d.ToolKind = now, "shell"
		require.NoError(t, db.Create(&d).Error)
	}
	get := func(query string) (int, decisionPage) {
		t.Helper()
		w := apitest.PerformAuthRequest(f.router, "GET", "/api/v1/tool-decisions"+query, nil, f.admin.APIKey)
		if w.Code == http.StatusOK {
			assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		}
		var out decisionPage
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return w.Code, out
	}
	at := func(ago time.Duration) string { return url.QueryEscape(now.Add(-ago).Format(time.RFC3339Nano)) }
	week := "&from=" + at(7*24*time.Hour)
	for query, want := range map[string]string{
		"":                               "abc", // of the last day
		"?" + week:                       "abcd",
		"?to=" + at(24*time.Hour) + week: "d",
		"?from=" + at(time.Minute):       "ab",
		"?agent_type=codex":              "c",
		"?session_id=s":                  "b",
		"?pack_id=eng&rule_id=rm":        "a",
		"?rule_id=other":                 "",
		"?outcome=deny":                  "a",
		"?outcome=none":                  "b",
		"?outcome=ask":                   "c",
		"?outcome=allow" + week:          "d",
		"?gap=any":                       "b",
		"?gap=none":                      "ac",
		"?gap=not_evaluable":             "b",
		"?user_id=99999" + week:          "d",
	} {
		code, out := get(query)
		assert.Equal(t, http.StatusOK, code, query)
		assert.Equal(t, want, out.ids(), query)
		assert.Nil(t, out.NextCursor, query)
	}
	_, page := get("?limit=2")
	assert.Equal(t, "ab", page.ids())
	assert.Equal(t, f.member.Email, page.Data[0].UserEmail)
	assert.Equal(t, []string{"toolu_1", "turn-1", "", ""}, []string{page.Data[0].ToolCallID, page.Data[0].TurnID, page.Data[1].ToolCallID, page.Data[1].TurnID})
	require.NotNil(t, page.NextCursor)
	_, page = get("?limit=2&cursor=" + *page.NextCursor)
	assert.Equal(t, "c", page.ids())
	assert.Nil(t, page.NextCursor)

	for _, query := range []string{"?from=x", "?to=yesterday", "?user_id=0", "?user_id=x", "?outcome=maybe", "?limit=0", "?limit=201", "?limit=abc", "?cursor=x",
		"?from=2026-12-02T00:00:00Z&to=2026-12-01T00:00:00Z"} {
		code, _ := get(query)
		assert.Equal(t, http.StatusBadRequest, code, query)
	}
	assert.Equal(t, http.StatusForbidden, apitest.PerformAuthRequest(f.router, "GET", "/api/v1/tool-decisions", nil, f.member.APIKey).Code)
	withDeviceGrant(t, false)
	code, _ := get("")
	assert.Equal(t, http.StatusPaymentRequired, code)
}

func TestToolDecisionsAPI_Rights(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("custom roles grant only in Enterprise")
	}
	withDeviceGrant(t, true)
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	now := time.Now().UTC()
	require.NoError(t, db.Create(&models.ToolDecision{DecisionID: "a-00000000000000", DecidedAt: now, ReceivedAt: now, UserID: f.member.ID, ToolKind: "shell"}).Error)
	for name, tc := range map[string]struct {
		perms []string
		want  int
		email string
	}{
		"others":    {[]string{"policy-packs:read", "users:read", "compliance:read"}, http.StatusForbidden, ""},
		"decisions": {[]string{"tool-decisions:read"}, http.StatusOK, ""},
		"both":      {[]string{"tool-decisions:read", "users:read"}, http.StatusOK, f.member.Email},
	} {
		role := &models.Role{Name: name, Slug: name, Permissions: tc.perms}
		require.NoError(t, db.Create(role).Error)
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = name+"@tyk.io", name, "hash", true
		require.NoError(t, u.Create(db))
		require.NoError(t, db.Create(&models.RoleBinding{SubjectType: models.RoleBindingSubjectUser, SubjectID: u.ID, RoleID: role.ID, ScopeType: rbac.ScopeTypeGlobal}).Error)
		w := apitest.PerformAuthRequest(f.router, "GET", "/api/v1/tool-decisions", nil, u.APIKey)
		require.Equal(t, tc.want, w.Code, name)
		assert.Equal(t, tc.want, apitest.PerformAuthRequest(f.router, "GET", "/api/v1/tool-decision-settings", nil, u.APIKey).Code, name)
		assert.Equal(t, http.StatusForbidden, apitest.PerformAuthRequest(f.router, "PUT", "/api/v1/tool-decision-settings", map[string]any{"retention_days": 1}, u.APIKey).Code, name)
		if tc.want != http.StatusOK {
			continue
		}
		var out decisionPage
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.Len(t, out.Data, 1)
		assert.Equal(t, tc.email, out.Data[0].UserEmail, name)
		assert.Equal(t, tc.email != "", out.Data[0].UserName != "", name)
	}
}

func TestToolDecisionSettings(t *testing.T) {
	withDeviceGrant(t, true)
	f := setupLifecycleAPI(t)
	call := func(method string, body any, key string) (int, string, ToolDecisionSettingsResponse) {
		t.Helper()
		w := apitest.PerformAuthRequest(f.router, method, "/api/v1/tool-decision-settings", body, key)
		var out struct{ Data ToolDecisionSettingsResponse }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return w.Code, w.Body.String(), out.Data
	}
	code, answer, _ := call("GET", nil, f.admin.APIKey)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, answer, `"retention_days":30,"default_retention_days":30,"max_retention_days":365,"oldest_decision_at":null`)

	old := time.Now().UTC().AddDate(0, 0, -9).Truncate(time.Microsecond)
	require.NoError(t, f.api.service.DB.Create(&models.ToolDecision{DecisionID: "a-00000000000000", DecidedAt: old, ReceivedAt: old, ToolKind: "shell"}).Error)
	code, _, got := call("PUT", map[string]any{"retention_days": 7}, f.admin.APIKey)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, 7, got.RetentionDays)
	assert.WithinDuration(t, time.Now(), got.Now, time.Minute)
	require.NotNil(t, got.OldestDecisionAt)
	assert.True(t, old.Equal(*got.OldestDecisionAt))

	for _, body := range []any{map[string]any{}, map[string]any{"retention_days": 0}, map[string]any{"retention_days": 366}, map[string]any{"retention_days": "7"}} {
		code, answer, _ := call("PUT", body, f.admin.APIKey)
		assert.Equal(t, http.StatusBadRequest, code, body)
		assert.Contains(t, answer, "retention_days must be ")
		assert.NotContains(t, answer, "ToolDecisionSettingsInput")
	}
	for method, body := range map[string]any{"GET": nil, "PUT": map[string]any{"retention_days": 1}} {
		code, _, _ := call(method, body, f.member.APIKey)
		assert.Equal(t, http.StatusForbidden, code, method)
	}
	_, _, got = call("GET", nil, f.admin.APIKey)
	assert.Equal(t, 7, got.RetentionDays)

	// Nothing is saved if the answer cannot be made.
	db := f.api.service.DB
	require.NoError(t, db.Migrator().RenameTable("tool_decisions", "tool_decisions_away"))
	code, _, _ = call("PUT", map[string]any{"retention_days": 1}, f.admin.APIKey)
	assert.Equal(t, http.StatusInternalServerError, code)
	days, err := models.ToolDecisionRetentionDays(db)
	require.NoError(t, err)
	assert.Equal(t, 7, days)
	withDeviceGrant(t, false)
	code, _, _ = call("GET", nil, f.admin.APIKey)
	assert.Equal(t, http.StatusPaymentRequired, code)
}

// The audit trail has the values before and after, and nothing of a refused
// change.
func TestToolDecisionSettings_Audited(t *testing.T) {
	withDeviceGrant(t, true)
	api, _ := setupTestAPI(t)
	trail := &reportedChanges{Service: audit.NewService(nil, config.AuditConfig{})}
	api.SetAuditService(trail)
	for _, days := range []int{0, 7} {
		performRequest(api.router, http.MethodPut, "/api/v1/tool-decision-settings", map[string]any{"retention_days": days})
	}
	require.Len(t, trail.changes, 1)
	assert.Equal(t, "1", trail.changes[0].ID)
	assert.Equal(t, 30, trail.changes[0].Old.(*models.ToolDecisionSettings).RetentionDays)
	assert.Equal(t, 7, trail.changes[0].New.(*models.ToolDecisionSettings).RetentionDays)
}
