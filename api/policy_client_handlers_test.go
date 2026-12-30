package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every endpoint records what it served, "not modified" and "no policy"
// too, and nothing when it served nothing.
func TestPolicyClients_Endpoints(t *testing.T) {
	for _, e := range []struct{ agentType, path, via string }{
		{models.AgentTypeClaudeCode, managedSettingsPath, models.PolicyViaManagedSettings},
		{models.AgentTypeClaudeCode, policyHelperPath, models.PolicyViaPolicyHelper},
		{models.AgentTypeCodex, codexBundlePath, models.PolicyViaConfigBundle},
	} {
		t.Run(e.path, func(t *testing.T) {
			f := newSettingsFixture(t)
			token := f.signIn(t, e.agentType, nil, time.Hour)
			require.NoError(t, f.db.Model(&models.AccessToken{}).Where("agent_type = ?", e.agentType).Update("family_id", "f1").Error)
			row := func() models.PolicyClient {
				t.Helper()
				var c models.PolicyClient
				require.NoError(t, f.db.Where("family_id = 'f1'").Take(&c).Error)
				return c
			}

			f.get(e.path, token, "")
			c := row()
			require.NotNil(t, c.ServedAt)
			assert.Empty(t, c.ServedPackID, "told that there is no policy")
			assert.Equal(t, e.via, c.ServedVia)
			assert.Equal(t, f.user.ID, c.UserID)
			assert.InDelta(t, 3600, c.TokenTTLSeconds, 1)

			f.publish(t, "eng", "one")
			f.assignTo(t, e.agentType, nil, "eng")
			w := f.get(e.path, token, "")
			require.Equal(t, http.StatusOK, w.Code)
			c = row()
			assert.Equal(t, []string{"eng", "1", ""}, []string{c.ServedPackID, c.ServedVersion, c.ReportedETag})

			if etag := w.Header().Get("ETag"); etag != "" {
				long := time.Now().UTC().Add(-time.Hour)
				require.NoError(t, f.db.Model(&models.PolicyClient{}).Where("family_id = 'f1'").Update("served_at", long).Error)
				require.Equal(t, http.StatusNotModified, f.get(e.path, token, etag).Code)
				c = row()
				assert.Equal(t, etag, c.ReportedETag)
				assert.True(t, c.ServedAt.After(long))
			}

			require.NoError(t, f.db.Exec("UPDATE policy_packs SET current_version = 'x'").Error)
			require.GreaterOrEqual(t, f.get(e.path, token, "").Code, 500)
			assert.Equal(t, "1", row().ServedVersion)
		})
	}
}

// The table is only for the administrator's view: whatever it says, the
// answers and who gets them are the same, and so is a failed write.
func TestPolicyClients_DecideNothing(t *testing.T) {
	f := newSettingsFixture(t)
	f.publish(t, "eng", "one")
	f.assign(t, nil, "eng")
	token := f.signIn(t, models.AgentTypeClaudeCode, nil, time.Hour)
	require.NoError(t, f.db.Model(&models.AccessToken{}).Where("agent_type <> ''").Update("family_id", "f1").Error)
	want := f.get(managedSettingsPath, token, "")
	require.Equal(t, http.StatusOK, want.Code)

	require.NoError(t, f.db.Model(&models.PolicyClient{}).Where("family_id = 'f1'").Updates(map[string]any{
		"served_pack_id": "other", "served_version": "9", "assigned_pack_id": "other", "reported_etag": want.Header().Get("ETag"),
		"user_id": 999, "expires_at": time.Now().UTC().Add(-time.Hour)}).Error)
	got := f.get(managedSettingsPath, token, "")
	assert.Equal(t, http.StatusOK, got.Code)
	assert.Equal(t, want.Body.String(), got.Body.String())

	require.NoError(t, f.db.Migrator().DropTable(&models.PolicyClient{}))
	got = f.get(managedSettingsPath, token, "")
	assert.Equal(t, http.StatusOK, got.Code)
	assert.Equal(t, want.Body.String(), got.Body.String())
}

func TestPolicyClientsAPI(t *testing.T) {
	withDeviceGrant(t, true)
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	now := time.Now().UTC()
	project := uint(7)
	for _, c := range []models.PolicyClient{
		{FamilyID: "a", UserID: f.member.ID, AgentType: models.AgentTypeClaudeCode, ProjectID: &project},
		{FamilyID: "b", UserID: f.member.ID, AgentType: models.AgentTypeCodex, ServedAt: &now, ServedPackID: "eng", ServedVersion: "1"},
	} {
		c.AssignedAt, c.TokenIssuedAt, c.TokenTTLSeconds, c.ExpiresAt = now, now, 3600, now.Add(time.Hour)
		require.NoError(t, db.Create(&c).Error)
	}
	for query, want := range map[string]struct {
		status, n int
		total     string
	}{
		"":                                   {200, 2, "2"},
		"?page_size=1":                       {200, 1, "2"},
		"?page_size=1&page=3":                {200, 0, "2"},
		"?page_size=1&all=true":              {200, 2, "2"},
		"?state=pending":                     {200, 1, "1"},
		"?state=nope":                        {400, 0, ""},
		"?pack_id=eng":                       {200, 1, "1"},
		"?agent_type=claude_code":            {200, 1, "1"},
		"?project_id=7":                      {200, 1, "1"},
		"?project_id=x":                      {400, 0, ""},
		"?user_id=0":                         {400, 0, ""},
		"?user_id=99999":                     {200, 0, "0"},
		"?agent_type=codex&state=not_in_use": {200, 0, "0"},
	} {
		w := apitest.PerformAuthRequest(f.router, "GET", "/api/v1/policy-clients"+query, nil, f.admin.APIKey)
		require.Equal(t, want.status, w.Code, "%s: %s", query, w.Body.String())
		var out struct{ Data []services.PolicyClientStatus }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		assert.Len(t, out.Data, want.n, query)
		assert.Equal(t, want.total, w.Header().Get("X-Total-Count"), query)
	}
	assert.Equal(t, http.StatusForbidden, apitest.PerformAuthRequest(f.router, "GET", "/api/v1/policy-clients", nil, f.member.APIKey).Code)

	withDeviceGrant(t, false)
	assert.Equal(t, http.StatusPaymentRequired, apitest.PerformAuthRequest(f.router, "GET", "/api/v1/policy-clients", nil, f.admin.APIKey).Code)
}

// The list names users, so it needs the right to read them as well.
func TestPolicyClientsAPI_NeedsBothRights(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("custom roles grant only in Enterprise")
	}
	withDeviceGrant(t, true)
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	for name, tc := range map[string]struct {
		perms []string
		want  int
	}{
		"packs": {[]string{"policy-packs:read"}, http.StatusForbidden},
		"users": {[]string{"users:read"}, http.StatusForbidden},
		"both":  {[]string{"policy-packs:read", "users:read"}, http.StatusOK},
	} {
		role := &models.Role{Name: name, Slug: name, Permissions: tc.perms}
		require.NoError(t, db.Create(role).Error)
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = name+"@tyk.io", name, "hash", true
		require.NoError(t, u.Create(db))
		require.NoError(t, db.Create(&models.RoleBinding{SubjectType: models.RoleBindingSubjectUser, SubjectID: u.ID, RoleID: role.ID, ScopeType: rbac.ScopeTypeGlobal}).Error)
		assert.Equal(t, tc.want, apitest.PerformAuthRequest(f.router, "GET", "/api/v1/policy-clients", nil, u.APIKey).Code, name)
	}
}

// What a client last did with its tool rules (TAS-109).
func TestPolicyClientsAPI_ToolRules(t *testing.T) {
	withDeviceGrant(t, true)
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	now, none, second := time.Now().UTC(), "", "2"
	for id, c := range map[string]models.PolicyClient{"never": {}, "none": {BundleVersion: &none}, "sent": {BundleVersion: &second, LastUploadAt: &now}} {
		c.FamilyID, c.UserID, c.AgentType = id, f.member.ID, models.AgentTypeCodex
		c.AssignedAt, c.TokenIssuedAt, c.TokenTTLSeconds, c.ExpiresAt = now, now, 3600, now.Add(time.Hour)
		require.NoError(t, db.Create(&c).Error)
	}
	w := apitest.PerformAuthRequest(f.router, "GET", "/api/v1/policy-clients", nil, f.admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code)
	var out struct{ Data []map[string]any }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	got := map[string][]any{}
	for _, c := range out.Data {
		got[c["id"].(string)] = []any{c["rules_version"], c["last_upload_at"] != nil}
	}
	assert.Equal(t, map[string][]any{"never": {nil, false}, "none": {"", false}, "sent": {"2", true}}, got)
}

func TestPolicyClients_GoWithTheUser(t *testing.T) {
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	now := time.Now().UTC()
	for id, user := range map[string]uint{"a": f.member.ID, "b": f.admin.ID} {
		require.NoError(t, db.Create(&models.PolicyClient{FamilyID: id, UserID: user, AgentType: models.AgentTypeCodex,
			AssignedAt: now, TokenIssuedAt: now, TokenTTLSeconds: 3600, ExpiresAt: now.Add(time.Hour)}).Error)
	}
	require.NoError(t, f.api.service.DeleteUser(f.member))
	var left []string
	require.NoError(t, db.Model(&models.PolicyClient{}).Pluck("family_id", &left).Error)
	assert.Equal(t, []string{"b"}, left)
}
