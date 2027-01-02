package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
)

func TestDeveloperCosts(t *testing.T) {
	const path, dates = "/api/v1/analytics/developer-costs", "?start_date=2026-12-01&end_date=2026-12-07"
	api, db := setupTestAPI(t)
	// The router of the tests has no caller, and the handlers ask for one's permissions.
	router := gin.New()
	router.Use(func(c *gin.Context) {
		authz.WithContext(c, authz.NewContext(7, false, func() (authz.Set, error) {
			return authz.NewSet(authz.Read("vendor-usage"), authz.Read("analytics")), nil
		}))
	})
	router.GET(path, api.getDeveloperCosts)
	router.GET(path+"/entries", api.getDeveloperCostEntries)
	get := func(path string, status int, out any) string {
		t.Helper()
		w := performRequest(router, "GET", path, nil)
		require.Equal(t, status, w.Code, "%s: %s", path, w.Body)
		if out != nil {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), out))
		}
		return w.Body.String()
	}
	if !config.IsEnterprise() {
		assert.Contains(t, get(path+dates, http.StatusPaymentRequired, nil), authz.CodeEnterpriseRequired)
		assert.Contains(t, get(path+"/entries"+dates+"&user_id=1", http.StatusPaymentRequired, nil), authz.CodeEnterpriseRequired)
		return
	}
	var report DeveloperCostReport
	get(path+dates, http.StatusOK, &report)
	assert.Empty(t, report.Data)
	assert.Nil(t, report.Progress.CountedFrom)

	team := models.Group{Name: "Platform"}
	require.NoError(t, db.Create(&team).Error)
	users := make([]models.User, 3)
	day := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	for i := range users {
		users[i] = models.User{Name: fmt.Sprintf("Dev %d", i), Email: fmt.Sprintf("dev%d@example.com", i)}
		require.NoError(t, db.Create(&users[i]).Error)
		require.NoError(t, db.Create(&models.AgentSpendDay{Day: day, UserID: users[i].ID, Currency: "USD", Requests: 2, Cost: float64(10000 * (i + 1))}).Error)
	}
	require.NoError(t, db.Model(&team).Association("Users").Append(&users[0]))
	cost := int64(4_000_000_000)
	for _, r := range []models.VendorUsageDay{
		{Vendor: "grok", Product: "grok_build", Actor: users[0].Email, Currency: "USD"},
		{Vendor: "anthropic", Product: "claude_code", Actor: users[0].Email, Currency: "USD"},
		{Vendor: "grok", Product: "grok_build", Actor: "someone@example.com", Currency: "EUR"},
	} {
		r.ConnectorID, r.Day, r.ActorType, r.CostNanos = 1, day, models.VendorActorUser, &cost
		require.NoError(t, db.Create(&r).Error)
	}

	usd := func(amount float64) []DeveloperCostAmount {
		return []DeveloperCostAmount{{Currency: "USD", Amount: amount}}
	}
	get(path+dates, http.StatusOK, &report)
	require.Len(t, report.Data, 3)
	assert.Equal(t, users[0].ID, report.Data[0].UserID, "most expensive first")
	assert.Equal(t, "Platform", report.Data[0].TeamName)
	assert.Equal(t, DeveloperCosts{Gateway: usd(1), Billed: usd(4), Total: usd(5), API: usd(4), Credits: []DeveloperCostCredits{}}, report.Data[0].DeveloperCosts)
	assert.Equal(t, []DeveloperCostAmount{{"USD", 10}, {"EUR", 4}}, report.Total.Total)
	assert.Equal(t, 1, report.Unmatched)

	report = DeveloperCostReport{}
	get(path+dates+"&page=2&page_size=2", http.StatusOK, &report)
	assert.Len(t, report.Data, 1)
	assert.EqualValues(t, 3, report.Meta.TotalCount)
	get(path+dates+"&search=DEV1", http.StatusOK, &report)
	require.Len(t, report.Data, 1)
	assert.Equal(t, users[1].ID, report.Data[0].UserID)
	assert.Equal(t, 3, report.Developers)
	get(path+dates+fmt.Sprintf("&team_id=%d", team.ID), http.StatusOK, &report)
	assert.Len(t, report.Data, 1)
	report = DeveloperCostReport{}
	get(path+dates+"&group_by=team", http.StatusOK, &report)
	require.NotEmpty(t, report.Data)
	developers := 0
	for _, r := range report.Data {
		developers += r.Users
	}
	assert.Equal(t, 3, developers)
	report = DeveloperCostReport{}
	get(path+dates+"&group_by=unmatched", http.StatusOK, &report)
	require.Len(t, report.Data, 1)
	assert.Equal(t, "someone@example.com", report.Data[0].Actor)
	assert.Equal(t, "Grok Build", report.Data[0].VendorName)

	var entries DeveloperCostEntries
	get(path+"/entries"+dates+fmt.Sprintf("&user_id=%d", users[0].ID), http.StatusOK, &entries)
	require.Len(t, entries.Data, 3)
	four, one, two := 4.0, 1.0, int64(2)
	assert.Equal(t, []DeveloperCostEntry{
		{Day: "2026-12-02", Currency: "USD", Amount: &one, InTotal: true, Requests: &two},
		{Day: "2026-12-02", Vendor: "anthropic", VendorName: "Anthropic (Claude Code)", Product: "claude_code", Currency: "USD", Amount: &four},
		{Day: "2026-12-02", Vendor: "grok", VendorName: "Grok Build", Product: "grok_build", Currency: "USD", Amount: &four, InTotal: true},
	}, entries.Data)
	get(path+"/entries"+dates+"&vendor=grok&actor_type=user&actor=someone@example.com", http.StatusOK, &entries)
	assert.Len(t, entries.Data, 1)

	for _, query := range []string{"", "?start_date=2026-12-08&end_date=2026-12-01", "?start_date=2025-01-01&end_date=2026-12-01", dates + "&page=0", dates + "&page_size=201", dates + "&group_by=a", dates + "&team_id=a"} {
		get(path+query, http.StatusBadRequest, nil)
	}
	for _, query := range []string{dates, dates + "&user_id=0", dates + "&user_id=a", dates + "&vendor=grok"} {
		get(path+"/entries"+query, http.StatusBadRequest, nil)
	}
	get(path+"/entries"+dates+"&user_id=99999", http.StatusNotFound, nil)
}

// The right to read vendor usage is not enough.
func TestDeveloperCosts_NeedAnalytics(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("Enterprise only")
	}
	api, _ := setupTestAPI(t)
	for _, handler := range []gin.HandlerFunc{api.getDeveloperCosts, api.getDeveloperCostEntries} {
		for perm, status := range map[string]int{"traces": http.StatusForbidden, "analytics": http.StatusOK} {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/?start_date=2026-12-01&end_date=2026-12-07&vendor=a&actor_type=user&actor=a", nil)
			authz.WithContext(c, authz.NewContext(7, false, func() (authz.Set, error) {
				return authz.NewSet(authz.Read("vendor-usage"), authz.Read(perm)), nil
			}))
			handler(c)
			assert.Equal(t, status, w.Code, perm)
		}
	}
}

func TestVendorSeatPrices(t *testing.T) {
	const path = "/api/v1/vendor-seat-prices"
	api, _ := setupTestAPI(t)
	trail := &reportedChanges{Service: audit.NewService(nil, config.AuditConfig{})}
	api.SetAuditService(trail)
	call := func(method, path string, body any, status int, out any) {
		t.Helper()
		w := performRequest(api.router, method, path, body)
		require.Equal(t, status, w.Code, "%s %s %v: %s", method, path, body, w.Body)
		if out != nil {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), out))
		}
	}
	input := func(change gin.H) gin.H {
		in := gin.H{"vendor": "anthropic", "valid_from": "2026-12-01", "price": 25.5, "currency": "USD", "seats": 10}
		for k, v := range change {
			in[k] = v
		}
		return in
	}
	if !config.IsEnterprise() {
		call("GET", path, nil, http.StatusPaymentRequired, nil)
		call("PUT", path, input(nil), http.StatusPaymentRequired, nil)
		call("DELETE", path+"/1", nil, http.StatusPaymentRequired, nil)
		return
	}
	for name, change := range map[string]gin.H{
		"unknown vendor": {"vendor": "a"}, "vendor that bills its seats": {"vendor": "github_copilot"}, "no day": {"valid_from": ""}, "day": {"valid_from": "2026-12-01T00:00:00Z"},
		"early": {"valid_from": "0001-01-01"}, "no price": {"price": nil}, "negative": {"price": -1}, "large": {"price": 1e12}, "currency": {"currency": "usd"}, "long currency": {"currency": "credits"},
		"no seats": {"seats": nil}, "negative seats": {"seats": -1}, "too much in all": {"price": 1e6, "seats": 1_000_000},
	} {
		t.Run(name, func(t *testing.T) { call("PUT", path, input(change), http.StatusBadRequest, nil) })
	}
	for want, change := range map[string]gin.H{
		"the number of seats has to be 0 to 1000000":                          {"seats": 2_000_000},
		"the currency has to be a code of three capital letters, such as USD": {"currency": "usd"},
		"the seats of this vendor have no price here":                         {"vendor": "a"},
		"the day is out of range":                                             {"valid_from": "0001-01-01"},
		"the price is out of range":                                           {"price": 1e6, "seats": 1_000_000},
	} {
		var out ErrorResponse
		call("PUT", path, input(change), http.StatusBadRequest, &out)
		require.Len(t, out.Errors, 1)
		assert.Equal(t, want, out.Errors[0].Detail)
	}
	call("PUT", path, input(nil), http.StatusNoContent, nil)
	call("PUT", path, input(gin.H{"seats": 12}), http.StatusNoContent, nil)
	call("PUT", path, input(gin.H{"valid_from": "2026-12-15", "seats": 0}), http.StatusNoContent, nil)
	var list VendorSeatPricesResponse
	call("GET", path, nil, http.StatusOK, &list)
	require.Len(t, list.Data, 2, "one for a day")
	assert.Equal(t, VendorSeatPrice{ID: list.Data[1].ID, Vendor: "anthropic", ValidFrom: "2026-12-01", Price: 25.5, Currency: "USD", Seats: 12}, list.Data[1])
	notes := map[string]bool{}
	for _, v := range list.Vendors {
		notes[v.ID] = v.Note != ""
	}
	assert.Equal(t, map[string]bool{"anthropic": true, "chatgpt": false, "grok": false}, notes)
	call("DELETE", fmt.Sprintf("%s/%d", path, list.Data[0].ID), nil, http.StatusNoContent, nil)
	call("DELETE", fmt.Sprintf("%s/%d", path, list.Data[0].ID), nil, http.StatusNotFound, nil)
	call("DELETE", path+"/a", nil, http.StatusNotFound, nil)

	require.Len(t, trail.changes, 4)
	assert.Nil(t, trail.changes[0].Old)
	assert.NotNil(t, trail.changes[1].Old)
	assert.Nil(t, trail.changes[3].New)
}
