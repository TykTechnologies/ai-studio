package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
)

func TestBypassFindings_CommunityEdition(t *testing.T) {
	if config.IsEnterprise() {
		t.Skip("Community Edition")
	}
	api, _ := setupTestAPI(t)
	for _, r := range [][2]string{{"GET", "/api/v1/bypass-findings"}, {"GET", "/api/v1/bypass-findings/unverifiable-calls"}, {"PUT", "/api/v1/bypass-findings/1/status"}} {
		w := performRequest(api.router, r[0], r[1], gin.H{"status": "acknowledged"})
		assert.Equal(t, http.StatusPaymentRequired, w.Code)
		assert.Contains(t, w.Body.String(), authz.CodeEnterpriseRequired)
	}
}

func TestBypassFindings(t *testing.T) {
	f := newIntegrityFixture(t)
	reads := f.reader("reads", "vendor-usage:read")
	names := f.reader("names", "vendor-usage:read", "users:read")
	writes := f.reader("writes", "vendor-usage:read", "vendor-usage:write", "users:read")
	none := f.reader("none", "users:read")
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	rows := []*models.BypassFinding{
		{Type: models.BypassNotOnGateway, Vendor: "anthropic", Actor: "none@tyk.io", AgentType: "claude_code", UserID: none.ID, Status: models.BypassOpen, FirstSeenAt: day, LastSeenAt: day.AddDate(0, 0, 3)},
		{Type: models.BypassUnknownKey, Vendor: "anthropic", Actor: "ci\u202e", AgentType: "claude_code", Status: models.BypassAcknowledged, FirstSeenAt: day, LastSeenAt: day.AddDate(0, 0, 2)},
		{Type: models.BypassOldClient, AgentType: "codex", UserID: none.ID, Detail: "0.9", Status: models.BypassOpen, FirstSeenAt: day, LastSeenAt: day.AddDate(0, 0, 1)},
	}
	for _, r := range rows {
		require.NoError(t, f.db.Create(r).Error)
	}
	var got struct {
		Data []BypassFindingResponse
		Meta IntegrityListMeta
	}
	list := func(as *models.User, query string) []BypassFindingResponse {
		t.Helper()
		f.call(http.StatusOK, as, "GET", "/bypass-findings"+query, nil, &got)
		return got.Data
	}
	all := list(names, "")
	require.Len(t, all, 3)
	assert.Equal(t, BypassFindingResponse{ID: rows[0].ID, Type: models.BypassNotOnGateway, Vendor: "anthropic", VendorName: all[0].VendorName, Actor: "none@tyk.io", AgentType: "claude_code",
		User: &IntegrityUser{ID: none.ID, Name: "none", Email: "none@tyk.io"}, Status: "open", FirstSeenOn: "2026-12-01", LastSeenOn: "2026-12-04"}, all[0])
	assert.NotEmpty(t, all[0].VendorName)
	assert.Equal(t, "ci\ufffd", all[1].Actor)
	assert.Nil(t, all[1].User)
	assert.Equal(t, &IntegrityUser{ID: none.ID}, list(reads, "")[0].User, "no names without users:read")
	assert.Len(t, list(reads, "?status=open"), 2)
	assert.Len(t, list(reads, "?type=old_client"), 1)
	require.Len(t, list(reads, fmt.Sprintf("?id=%d", rows[1].ID)), 1)
	assert.Equal(t, rows[1].ID, got.Data[0].ID)
	assert.Equal(t, rows[1].ID, list(reads, "?page=2&page_size=1")[0].ID)
	assert.Equal(t, IntegrityListMeta{TotalCount: 3, Page: 2, PageSize: 1}, got.Meta)
	for _, bad := range []string{"?status=x", "?type=x", "?id=x", "?page=0"} {
		f.call(http.StatusBadRequest, reads, "GET", "/bypass-findings"+bad, nil, nil)
	}
	f.call(http.StatusForbidden, none, "GET", "/bypass-findings", nil, nil)

	path := func(r *models.BypassFinding) string { return fmt.Sprintf("/bypass-findings/%d/status", r.ID) }
	f.call(http.StatusForbidden, reads, "PUT", path(rows[0]), gin.H{"status": "acknowledged"}, nil)
	var one struct{ Data BypassFindingResponse }
	for range 2 { // the second time nothing changes
		f.call(http.StatusOK, writes, "PUT", path(rows[0]), gin.H{"status": "acknowledged"}, &one)
		assert.Equal(t, "acknowledged", one.Data.Status)
		assert.Equal(t, writes.ID, one.Data.AcknowledgedBy.ID)
	}
	require.Len(t, f.trail.changes, 1)
	assert.Equal(t, []string{"open", "acknowledged"}, []string{f.trail.changes[0].Old.(*models.BypassFinding).Status, f.trail.changes[0].New.(*models.BypassFinding).Status})
	f.call(http.StatusOK, writes, "PUT", path(rows[1]), gin.H{"status": "gateway"}, &one)
	f.call(http.StatusOK, writes, "PUT", path(rows[1]), gin.H{"status": "open"}, &one)
	assert.Nil(t, one.Data.AcknowledgedBy)
	f.call(http.StatusBadRequest, writes, "PUT", path(rows[2]), gin.H{"status": "gateway"}, nil)
	f.call(http.StatusBadRequest, writes, "PUT", path(rows[2]), gin.H{"status": "closed"}, nil)
	f.call(http.StatusBadRequest, writes, "PUT", path(rows[2]), gin.H{}, nil)
	f.call(http.StatusNotFound, writes, "PUT", "/bypass-findings/99/status", gin.H{"status": "open"}, nil)
	f.call(http.StatusNotFound, writes, "PUT", "/bypass-findings/x/status", gin.H{"status": "open"}, nil)
	assert.Len(t, f.trail.changes, 3)
}

func TestUnverifiableCalls(t *testing.T) {
	f := newIntegrityFixture(t)
	reads, none := f.reader("reads", "vendor-usage:read"), f.reader("none", "users:read")
	yesterday := models.UTCDay(time.Now()).Add(-time.Hour)
	require.NoError(t, f.db.Create(&models.LLMChatRecord{TimeStamp: yesterday, InteractionType: models.ProxyInteraction,
		AnalyticsIdentity: models.AnalyticsIdentity{CredentialType: "app_secret", AgentTypeID: "codex"}}).Error)
	var got struct {
		Data []UnverifiableCallsResponse
		Meta UnverifiableCallsMeta
	}
	require.Eventually(t, func() bool {
		got.Meta = UnverifiableCallsMeta{}
		f.call(http.StatusOK, reads, "GET", "/bypass-findings/unverifiable-calls", nil, &got)
		return !got.Meta.Pending
	}, 10*time.Second, 10*time.Millisecond)
	last := yesterday.Format(time.DateOnly)
	require.NotNil(t, got.Meta.CountedAt)
	assert.WithinDuration(t, time.Now(), *got.Meta.CountedAt, time.Minute)
	got.Meta.CountedAt = nil
	assert.Equal(t, []UnverifiableCallsResponse{{Credential: "app_key", AgentType: "codex", Calls: 1, LastSeenOn: last}}, got.Data)
	assert.Equal(t, UnverifiableCallsMeta{From: yesterday.AddDate(0, 0, -6).Format(time.DateOnly), To: last}, got.Meta)
	f.call(http.StatusForbidden, none, "GET", "/bypass-findings/unverifiable-calls", nil, nil)
}
