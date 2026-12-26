package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/group_access"
)

// TAS-84 znqr.25: GET /apps/{id}/effective-permissions previews what an
// agent of the App may reach for a user: every resource the App holds,
// whether the user is entitled to it, and whether it is effective. It
// needs apps:read on the App and users:read.
func TestAppEffectivePermissionsAPI(t *testing.T) {
	api, admin, member := setupAuthzAPI(t)
	db := api.service.DB
	fast := &models.LLM{Name: "Fast", Vendor: models.OPENAI}
	big := &models.LLM{Name: "Big", Vendor: models.OPENAI}
	require.NoError(t, db.Create(fast).Error)
	require.NoError(t, db.Create(big).Error)
	tool := &models.Tool{Name: "Search"}
	require.NoError(t, db.Create(tool).Error)
	agent := &models.App{Name: "coder", UserID: admin.ID, Kind: models.AppKindAgent, LLMs: []models.LLM{*fast, *big}, Tools: []models.Tool{*tool}}
	require.NoError(t, db.Create(agent).Error)
	cat := &models.Catalogue{Name: "Main", LLMs: []models.LLM{*fast}}
	require.NoError(t, db.Create(cat).Error)
	require.NoError(t, db.Create(&models.Group{Name: "Eng", Users: []models.User{*member}, Catalogues: []models.Catalogue{*cat}}).Error)
	issuer := &models.TokenIssuer{Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.com", Enabled: true}
	require.NoError(t, db.Create(issuer).Error)
	require.NoError(t, db.Create(&models.UserExternalIdentity{UserID: member.ID, IssuerID: issuer.ID, Subject: "00u-member",
		Source: models.ExternalIdentityLinkedByAdmin, IssuerKey: issuer.LinkKey()}).Error)

	get := func(u *models.User, path string) (int, []byte) {
		w := apitest.PerformAuthRequest(api.router, "GET", path, nil, u.APIKey)
		return w.Code, w.Body.Bytes()
	}
	path := fmt.Sprintf("/api/v1/apps/%d/effective-permissions?user_id=%d", agent.ID, member.ID)

	code, body := get(admin, path)
	require.Equal(t, http.StatusOK, code, string(body))
	var resp EffectivePermissionsResponse
	require.NoError(t, json.Unmarshal(body, &resp))
	assert.Equal(t, agent.ID, resp.Data.AppID)
	assert.Equal(t, member.ID, resp.Data.UserID)
	assert.True(t, resp.Data.Linked)
	effective := map[string]bool{}
	for _, p := range resp.Data.Permissions {
		effective[string(p.Kind)+":"+p.Name] = p.Effective
		if !p.Effective {
			assert.Equal(t, delegation.ReasonNotEntitled, p.Reason)
		}
	}
	assert.False(t, resp.Data.Admin)
	if group_access.IsFilteringEnabled() {
		assert.False(t, resp.Data.Unrestricted)
		assert.Equal(t, map[string]bool{"llm:Fast": true, "llm:Big": false, "tool:Search": false}, effective,
			"the user's group reaches Fast only")
	} else {
		assert.True(t, resp.Data.Unrestricted)
		assert.Equal(t, map[string]bool{"llm:Fast": true, "llm:Big": true, "tool:Search": true}, effective,
			"no group filtering: the App's grants")
	}

	code, body = get(admin, fmt.Sprintf("/api/v1/apps/%d/effective-permissions?user_id=%d", agent.ID, admin.ID))
	require.Equal(t, http.StatusOK, code, string(body))
	require.NoError(t, json.Unmarshal(body, &resp))
	assert.False(t, resp.Data.Linked, "no token identity")
	assert.True(t, resp.Data.Admin)
	assert.True(t, resp.Data.Unrestricted, "an admin is unrestricted, in either edition")
	for _, p := range resp.Data.Permissions {
		assert.True(t, p.Entitled, "%s: the App's grants bound an admin", p.Name)
		assert.False(t, p.Effective, "%s: Microgateways do not know the user", p.Name)
		assert.Equal(t, delegation.ReasonNotProvisioned, p.Reason)
	}
	assert.Len(t, resp.Data.Permissions, 3, "but only the App's grants")

	// Every call of an agent that is not served is refused, whoever for.
	assert.Empty(t, resp.Data.AgentOff)
	set := func(model any, column string, value any) func() {
		return func() { require.NoError(t, db.Model(model).UpdateColumn(column, value).Error) }
	}
	key, err := models.NewCredential()
	require.NoError(t, err)
	key.Active = true
	require.NoError(t, db.Create(key).Error)
	set(agent, "credential_id", key.ID)()
	owner := &models.User{Name: "Owner", Email: "owner@example.com"}
	require.NoError(t, db.Create(owner).Error)
	set(agent, "user_id", owner.ID)()
	for _, tc := range []struct {
		off      string
		do, undo func()
	}{
		{"", func() {}, func() {}}, // its key on
		{models.AgentStatusSuspended, set(agent, "agent_status", models.AgentStatusSuspended), set(agent, "agent_status", models.AgentStatusActive)},
		{models.AgentStatusRevoked, set(agent, "agent_status", models.AgentStatusRevoked), set(agent, "agent_status", models.AgentStatusActive)},
		{services.AppOff, set(agent, "is_active", false), set(agent, "is_active", true)},
		{services.AppKeyOff, set(key, "active", false), set(key, "active", true)},
		{services.AppOwnerDisabled, set(owner, "disabled", true), set(owner, "disabled", false)},
	} {
		tc.do()
		for _, u := range []*models.User{member, admin} {
			code, body = get(admin, fmt.Sprintf("/api/v1/apps/%d/effective-permissions?user_id=%d", agent.ID, u.ID))
			require.Equal(t, http.StatusOK, code, string(body))
			resp = EffectivePermissionsResponse{}
			require.NoError(t, json.Unmarshal(body, &resp))
			assert.Equal(t, tc.off, resp.Data.AgentOff)
			require.Len(t, resp.Data.Permissions, 3)
			for _, p := range resp.Data.Permissions {
				if tc.off != "" {
					assert.False(t, p.Effective, "%s: %s", tc.off, p.Name)
					assert.Equal(t, delegation.ReasonAgentSuspended, p.Reason, tc.off)
				}
			}
			if tc.off == "" && u == member {
				assert.True(t, resp.Data.Permissions[0].Effective, "served")
			}
		}
		tc.undo()
	}

	code, _ = get(member, path)
	assert.Equal(t, http.StatusForbidden, code, "no apps:read")
	for bad, want := range map[string]int{
		fmt.Sprintf("/api/v1/apps/%d/effective-permissions", agent.ID):                http.StatusBadRequest,
		fmt.Sprintf("/api/v1/apps/%d/effective-permissions?user_id=x", agent.ID):      http.StatusBadRequest,
		fmt.Sprintf("/api/v1/apps/%d/effective-permissions?user_id=99999", agent.ID):  http.StatusNotFound,
		fmt.Sprintf("/api/v1/apps/99999/effective-permissions?user_id=%d", member.ID): http.StatusNotFound,
	} {
		code, body := get(admin, bad)
		assert.Equal(t, want, code, "%s: %s", bad, body)
	}

	// An App that is not an agent acts for no user: its tokens are served
	// as the App, with its grants.
	plain := &models.App{Name: "plain", UserID: admin.ID, LLMs: []models.LLM{*fast}}
	require.NoError(t, db.Create(plain).Error)
	code, body = get(admin, fmt.Sprintf("/api/v1/apps/%d/effective-permissions?user_id=%d", plain.ID, member.ID))
	assert.Equal(t, http.StatusBadRequest, code, string(body))
	assert.Contains(t, string(body), "app_not_agent")

	// apps:read without users:read: the user's entitlements are not shown.
	f := &workspaceFixture{api: api, db: db}
	g := authz.GlobalGrants(authz.NewSet(authz.Read("apps")))
	c, w := f.ctx(&g, fmt.Sprintf("user_id=%d", member.ID))
	c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(agent.ID)}}
	api.getAppEffectivePermissions(c)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), `"permission_denied"`, "the standard denial, naming users:read")
	assert.Contains(t, w.Body.String(), "users:read")
	g = authz.GlobalGrants(authz.NewSet(authz.Read("apps"), authz.Read("users")))
	c, w = f.ctx(&g, fmt.Sprintf("user_id=%d", member.ID))
	c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(agent.ID)}}
	api.getAppEffectivePermissions(c)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}
