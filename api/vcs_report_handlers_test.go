package api

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

func (f *settingsFixture) report(token, body string) *httptest.ResponseRecorder {
	return performOAuthRequest(f.router, "POST", "/x/codex/vcs-report", body, map[string]string{"Authorization": "Bearer " + token, "Content-Type": "application/json"})
}

func TestVCSReport(t *testing.T) {
	var logged bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	f := newToolRulesFixture(t)
	require.NoError(t, f.db.AutoMigrate(&models.VCSReport{}))
	project, _ := f.joinProject(t, "alpha")
	token := f.signIn(t, models.AgentTypeCodex, &project, time.Hour)
	reports := func() (out []models.VCSReport) {
		require.NoError(t, f.db.Order("id").Find(&out).Error)
		return out
	}

	w := f.report(token, `{"session_id":" s ","type":"git","repository":"https://user:s3cret@github.com/acme/shop.git","revision":"abc"}`)
	assert.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	got := reports()
	require.Len(t, got, 1)
	assert.Equal(t, []any{f.appID, f.user.ID, "s", "git", "https://github.com/acme/shop", "abc"},
		[]any{got[0].AppID, got[0].UserID, got[0].SessionID, got[0].Type, got[0].Repository, got[0].Revision})

	for body, status := range map[string]int{
		``: 400, `[]`: 400, `{}`: 400, `{"session_id":"  ","repository":"https://a.example.com/b"}`: 400,
		`{"session_id":"no call has it","repository":"https://a.example.com/b"}`:                                      400,
		`{"session_id":"t","repository":"/home/ann/s3cret"}`:                                                          400,
		`{"session_id":"t","repository":"https://u:s3cret@x@example.com/a"}`:                                          400,
		`{"session_id":"t","repository":"https://a.example.com/b","revision":"` + strings.Repeat("s3cret", 90) + `"}`: 400,
		`{"session_id":"` + strings.Repeat("s", maxVCSReportBody) + `"}`:                                              413,
	} {
		w := f.report(token, body)
		assert.Equal(t, status, w.Code, "%.80s", body)
		assert.NotContains(t, w.Body.String(), "s3cret")
	}
	assert.Len(t, reports(), 1)
	assert.Equal(t, http.StatusNoContent, f.report(token, `{"session_id":"s","type":"unknown","repository":""}`).Code)
	assert.Empty(t, reports())

	for _, token := range []string{"", "nope", f.signIn(t, models.AgentTypeClaudeCode, nil, time.Hour), f.signIn(t, models.AgentTypeCodex, nil, -time.Minute)} {
		assert.Equal(t, http.StatusUnauthorized, f.report(token, `{"session_id":"s","repository":"https://a.example.com/b"}`).Code)
	}
	// Without an App, no call can be of the session.
	none := f.signIn(t, models.AgentTypeCodex, nil, time.Hour)
	require.NoError(t, f.db.Model(&models.AccessToken{}).Where("id = (SELECT MAX(id) FROM access_tokens)").Update("app_id", nil).Error)
	assert.Equal(t, http.StatusNoContent, f.report(none, `{"session_id":"s","type":"git","repository":"https://a.example.com/b"}`).Code)
	assert.Empty(t, reports())
	require.NoError(t, f.db.Migrator().DropTable(&models.VCSReport{}))
	assert.Equal(t, http.StatusServiceUnavailable, f.report(token, `{"session_id":"s","repository":"https://a.example.com/b"}`).Code)
	assert.NotContains(t, logged.String(), "s3cret")
}

func TestVCSReport_TooOften(t *testing.T) {
	f := newToolRulesFixture(t)
	require.NoError(t, f.db.AutoMigrate(&models.VCSReport{}))
	now := time.Now()
	clock := func() time.Time { return now }
	f.api.authThrottle, f.api.uploads = newAuthThrottle(), newUploadLimiter()
	f.api.authThrottle.now, f.api.uploads.now = clock, clock
	token := f.signIn(t, models.AgentTypeCodex, nil, time.Hour)
	const body = `{"session_id":"s","type":"git","repository":"https://a.example.com/b"}`

	for range uploadReports.max {
		require.Equal(t, http.StatusNoContent, f.report(token, body).Code)
	}
	w := f.report(token, body)
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "1", w.Header().Get("Retry-After"))
	assert.Contains(t, w.Body.String(), "Too many reports.")
	assert.Equal(t, http.StatusOK, f.upload(token, `{"decisions":[]}`).Code, "decisions have a limit of their own")

	// What could not be stored does not count.
	now = now.Add(time.Second)
	require.NoError(t, f.db.Migrator().DropTable(&models.VCSReport{}))
	assert.Equal(t, http.StatusServiceUnavailable, f.report(token, body).Code)
	require.NoError(t, f.db.AutoMigrate(&models.VCSReport{}))
	for range 2 { // what a second gives back
		assert.Equal(t, http.StatusNoContent, f.report(token, body).Code)
	}
	assert.Equal(t, http.StatusTooManyRequests, f.report(token, body).Code)

	// Without a valid token, the address has a limit. Who has one still reports.
	for range limitReportsPerIP.Max {
		require.Equal(t, http.StatusUnauthorized, f.report("nope", body).Code)
	}
	assert.Equal(t, http.StatusTooManyRequests, f.report("nope", body).Code)
	now = now.Add(time.Second)
	assert.Equal(t, http.StatusNoContent, f.report(token, body).Code)
}
