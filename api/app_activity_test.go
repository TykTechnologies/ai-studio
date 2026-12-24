package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GET /analytics/app-activity gives the Agents list each row's spend this
// period, allocation and last seen in one call (TAS-118): only for the Apps
// the caller may see, last seen only with proxy-logs read.
func TestAppActivity(t *testing.T) {
	f := newWorkspaceFixture(t)
	require.NoError(t, analytics.Migrate(f.db))
	hundred := 100.0
	a1 := &models.App{Name: "a1", WorkspaceID: f.w1, MonthlyBudget: &hundred, Kind: models.AppKindAgent}
	a2 := &models.App{Name: "a2", WorkspaceID: f.w1, Kind: models.AppKindAgent}
	a3 := &models.App{Name: "a3", WorkspaceID: f.w2, Kind: models.AppKindAgent}
	for _, a := range []*models.App{a1, a2, a3} {
		require.NoError(t, f.db.Create(a).Error)
	}
	now := time.Now()
	seen1 := now.Add(-time.Hour).UTC().Truncate(time.Second)
	for _, l := range []*models.ProxyLog{
		{AppID: a1.ID, TimeStamp: seen1, ResponseCode: 200},
		{AppID: a1.ID, TimeStamp: now.Add(-48 * time.Hour), ResponseCode: 200},
		{AppID: a2.ID, TimeStamp: now.AddDate(0, 0, -120), ResponseCode: 200}, // older than 90 days
		{AppID: a3.ID, TimeStamp: now.Add(-2 * time.Hour), ResponseCode: 403},
	} {
		require.NoError(t, f.db.Create(l).Error)
	}
	// $25 this period for a1 (cost is stored x10000).
	require.NoError(t, f.db.Create(&models.LLMChatRecord{AppID: a1.ID, Cost: 250000, TimeStamp: now.Add(-time.Second)}).Error)

	all := authz.NewSet(authz.Read("apps"), authz.Read("analytics"), authz.Read("proxy-logs"))
	call := func(g authz.Grants, ids string) (int, AppActivityResponse) {
		c, w := f.ctx(&g, "app_ids="+ids)
		f.api.getAppActivity(c)
		var resp AppActivityResponse
		if w.Code == http.StatusOK {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp), w.Body.String())
		}
		return w.Code, resp
	}
	ids := uintStr(a1.ID) + "," + uintStr(a2.ID) + "," + uintStr(a3.ID)
	byID := func(resp AppActivityResponse) map[uint]AppActivityRow {
		out := map[uint]AppActivityRow{}
		for _, r := range resp.Data {
			out[r.AppID] = r
		}
		return out
	}

	t.Run("figures", func(t *testing.T) {
		code, resp := call(authz.GlobalGrants(all), ids+","+uintStr(a1.ID))
		require.Equal(t, http.StatusOK, code)
		assert.True(t, resp.LastSeenShown)
		rows := byID(resp)
		require.Len(t, rows, 3)

		r1 := rows[a1.ID]
		require.NotNil(t, r1.MonthlyBudget)
		assert.Equal(t, 100.0, *r1.MonthlyBudget, "allocation")
		require.NotNil(t, r1.LastSeen)
		assert.True(t, seen1.Equal(*r1.LastSeen), "a1 last seen: %v", r1.LastSeen)
		if budget.IsEnterpriseAvailable() {
			assert.InDelta(t, 25.0, r1.CurrentUsage, 1e-9)
			require.NotNil(t, r1.Percentage)
			assert.InDelta(t, 25.0, *r1.Percentage, 1e-9)
			assert.Equal(t, "USD", r1.Currency)
		} else {
			assert.Zero(t, r1.CurrentUsage, "CE tracks no spend, as the detail page")
		}

		r2 := rows[a2.ID]
		assert.Nil(t, r2.MonthlyBudget, "no allocation")
		assert.Nil(t, r2.Percentage)
		assert.Zero(t, r2.CurrentUsage)
		assert.Nil(t, r2.LastSeen, "seen only before the 90 days")
		assert.NotNil(t, rows[a3.ID].LastSeen, "a refused call is the agent being seen")
	})

	t.Run("only the Apps the caller may see", func(t *testing.T) {
		scoped := authz.Grants{Global: authz.NewSet(authz.Read("analytics"), authz.Read("proxy-logs")), Workspaces: map[uint]authz.Set{f.w1: authz.NewSet(authz.Read("apps"))}}
		code, resp := call(scoped, ids)
		require.Equal(t, http.StatusOK, code)
		rows := byID(resp)
		assert.Len(t, rows, 2)
		assert.NotContains(t, rows, a3.ID, "an App in another Workspace is left out")

		code, resp = call(authz.GlobalGrants(authz.NewSet(authz.Read("analytics"))), ids)
		require.Equal(t, http.StatusOK, code)
		assert.Empty(t, resp.Data, "no apps read: no Apps")
	})

	t.Run("last seen needs proxy-logs read", func(t *testing.T) {
		code, resp := call(authz.GlobalGrants(authz.NewSet(authz.Read("apps"), authz.Read("analytics"))), ids)
		require.Equal(t, http.StatusOK, code)
		assert.False(t, resp.LastSeenShown)
		require.Len(t, resp.Data, 3)
		for _, r := range resp.Data {
			assert.Nil(t, r.LastSeen, "app %d", r.AppID)
		}
	})

	// The agents list and the agent detail page both read last seen here,
	// the detail with its one id: an agent seen only through MCP calls is
	// seen in both, at the same time.
	t.Run("an MCP-only agent: the list and the detail agree", func(t *testing.T) {
		a4 := &models.App{Name: "a4", WorkspaceID: f.w1, Kind: models.AppKindAgent}
		require.NoError(t, f.db.Create(a4).Error)
		require.NoError(t, f.db.AutoMigrate(&models.MCPCallRecord{}))
		mcpSeen := now.Add(-30 * time.Minute).UTC().Truncate(time.Second)
		id := a4.ID
		require.NoError(t, f.db.Create(&models.MCPCallRecord{AppID: &id, ConnectionID: 1, Timestamp: mcpSeen}).Error)

		code, list := call(authz.GlobalGrants(all), ids+","+uintStr(a4.ID))
		require.Equal(t, http.StatusOK, code)
		listed := byID(list)[a4.ID]
		require.NotNil(t, listed.LastSeen, "the list sees the MCP call")
		assert.True(t, mcpSeen.Equal(*listed.LastSeen), "list: %v", listed.LastSeen)

		code, detail := call(authz.GlobalGrants(all), uintStr(a4.ID))
		require.Equal(t, http.StatusOK, code)
		require.Len(t, detail.Data, 1)
		require.NotNil(t, detail.Data[0].LastSeen, "the detail sees the MCP call")
		assert.True(t, listed.LastSeen.Equal(*detail.Data[0].LastSeen), "detail %v, list %v", detail.Data[0].LastSeen, listed.LastSeen)
	})

	t.Run("bad app_ids are a 400", func(t *testing.T) {
		many := strings.TrimSuffix(strings.Repeat("1,", maxActivityApps+1), ",")
		for _, bad := range []string{"", "0", "x", "1,,2", "-1", "1;DROP", many} {
			code, _ := call(authz.GlobalGrants(all), bad)
			assert.Equal(t, http.StatusBadRequest, code, "%q", bad)
		}
	})
}

// The route needs analytics read.
func TestAppActivity_RouteNeedsAnalyticsRead(t *testing.T) {
	api, admin, member := setupAuthzAPI(t)
	w := apitest.PerformAuthRequest(api.router, "GET", "/api/v1/analytics/app-activity?app_ids=1", nil, member.APIKey)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	w = apitest.PerformAuthRequest(api.router, "GET", "/api/v1/analytics/app-activity?app_ids=1", nil, admin.APIKey)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}
