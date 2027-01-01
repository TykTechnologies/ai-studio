package api

import (
	"encoding/hex"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
)

const (
	alertSpan     = "alerted-" // as the bytes of a span id
	alertSpanPath = "/agent-tracing/spans/616c65727465642d/integrity-alerts?app_id=3"
)

// newAlertLinkFixture has alert 1, for the tool "search", seen by session "one"
// in alertSpan, and agent tracing on.
func newAlertLinkFixture(t *testing.T) *integrityFixture {
	t.Helper()
	f := newIntegrityFixture(t)
	require.NoError(t, f.db.AutoMigrate(models.AgentTraceModels()...))
	f.api.service.AgentTracing = &recordingTracing{}
	f.api.service.AgentTraceRetention = 30 * 24 * time.Hour
	f.see("one", "docs", "search", contextledger.Hash{1}, alertSpan, contextledger.FlagTags)
	return f
}

// traced stores a span of an App, in testSessionID.
func (f *integrityFixture) traced(app uint, span string) {
	f.t.Helper()
	require.NoError(f.t, f.db.Create(&models.AgentTraceSpan{AppID: app, SpanID: []byte(span), TraceID: make([]byte, 16), SessionID: testSessionID,
		Kind: "llm_inference", Name: "chat", StartTime: time.Now().UTC(), Status: "ok", ContentState: "off"}).Error)
}

// links are the sessions of an alert by session id, without what is not a link.
func (f *integrityFixture) links(as *models.User, alert string) (map[string]agenttracing.CallTrace, string) {
	f.t.Helper()
	var got struct{ Data []IntegritySessionResponse }
	body := f.call(200, as, "GET", "/integrity-alerts/"+alert+"/sessions", nil, &got)
	out := map[string]agenttracing.CallTrace{}
	for _, s := range got.Data {
		out[s.SessionID] = agenttracing.CallTrace{SessionID: s.AgentSessionID, SpanID: s.AgentSpanID, Missing: s.TraceMissingReason}
	}
	return out, body
}

// From an alert to the step, and from that step to the same alert.
func TestIntegrityTraceLinks(t *testing.T) {
	f := newAlertLinkFixture(t)
	f.traced(3, alertSpan)
	f.traced(3, "no-alert")
	both := f.reader("both", "agent-integrity:read", "traces:read")

	got, _ := f.links(both, "1")
	require.Equal(t, map[string]agenttracing.CallTrace{"one": {SessionID: testSessionID, SpanID: hex.EncodeToString([]byte(alertSpan))}}, got)

	var list AgentSpanIntegrityAlertList
	body := f.call(200, both, "GET", alertSpanPath, nil, &list)
	require.Len(t, list.Data, 1)
	assert.EqualValues(t, 1, list.TotalCount)
	assert.Equal(t, []any{uint(1), "search", models.IntegrityAlertOpen, []string{contextledger.FlagTags}},
		[]any{list.Data[0].ID, list.Data[0].DisplayName, list.Data[0].Status, list.Data[0].Flags})
	assert.NotContains(t, body, f.member.Email, "the trace's side names no user of the session")

	// An approved alert, and one of a tool that is not watched, are still there.
	require.NoError(t, f.db.Model(&models.IntegrityAlert{}).Where("id = 1").Updates(map[string]any{"status": models.IntegrityAlertApproved, "flags": "[]"}).Error)
	f.call(200, both, "GET", alertSpanPath, nil, &list)
	require.Len(t, list.Data, 1)
	assert.Equal(t, models.IntegrityAlertApproved, list.Data[0].Status)
	f.call(200, f.admin, "PUT", "/tool-definitions/1/watch", map[string]any{"watched": false}, nil)
	require.NoError(t, f.db.Model(&models.IntegrityAlert{}).Where("id = 1").Update("status", models.IntegrityAlertOpen).Error)
	f.call(200, both, "GET", alertSpanPath, nil, &list)
	assert.Len(t, list.Data, 1)

	f.call(200, both, "GET", "/agent-tracing/spans/"+hex.EncodeToString([]byte("no-alert"))+"/integrity-alerts?app_id=3", nil, &list)
	assert.Equal(t, AgentSpanIntegrityAlertList{Data: []IntegrityAlertResponse{}}, list)
	f.call(404, both, "GET", "/agent-tracing/spans/0000000000000009/integrity-alerts?app_id=3", nil, nil)
	f.call(400, both, "GET", "/agent-tracing/spans/zz/integrity-alerts?app_id=3", nil, nil)
	f.call(400, both, "GET", "/agent-tracing/spans/616c65727465642d/integrity-alerts", nil, nil)
}

func TestIntegrityTraceLinks_Missing(t *testing.T) {
	f := newAlertLinkFixture(t)
	f.see("untraced", "docs", "search", contextledger.Hash{1}, "", contextledger.FlagTags)
	f.see("old", "docs", "search", contextledger.Hash{1}, "old-span", contextledger.FlagTags)
	// The row goes with the trace, but the retention does not run all the time.
	require.NoError(t, f.db.Model(&models.IntegrityAlertSession{}).Where("session_id = ?", "old").Update("seen_at", time.Now().UTC().Add(-31*24*time.Hour)).Error)
	// The same span id in another App is another call.
	f.traced(4, alertSpan)

	both := f.reader("both", "agent-integrity:read", "traces:read")
	got, _ := f.links(both, "1")
	assert.Equal(t, map[string]agenttracing.CallTrace{
		"one": {Missing: agenttracing.TraceUnavailable}, "untraced": {Missing: agenttracing.TraceNotTraced}, "old": {Missing: agenttracing.TraceExpired},
	}, got)
	var list AgentSpanIntegrityAlertList
	f.call(200, both, "GET", "/agent-tracing/spans/616c65727465642d/integrity-alerts?app_id=4", nil, &list)
	assert.Empty(t, list.Data)
}

// Without the right to the other side, nothing says that there is one.
func TestIntegrityTraceLinks_Rights(t *testing.T) {
	f := newAlertLinkFixture(t)
	f.see("untraced", "docs", "search", contextledger.Hash{1}, "", contextledger.FlagTags)
	f.traced(3, alertSpan)

	alertsOnly := f.reader("alerts", "agent-integrity:read", "analytics:read")
	_, body := f.links(alertsOnly, "1")
	assert.NotContains(t, body, `"trace_`)
	assert.NotContains(t, body, `"agent_s`)
	tracesOnly := f.reader("traces", "traces:read", "analytics:read")
	denied := f.call(403, tracesOnly, "GET", alertSpanPath, nil, nil)
	assert.Equal(t, denied, f.call(403, tracesOnly, "GET", "/agent-tracing/spans/0000000000000009/integrity-alerts?app_id=3", nil, nil))
	assert.Contains(t, denied, "agent-integrity:read")
	f.call(403, tracesOnly, "GET", "/integrity-alerts/1/sessions", nil, nil)
	f.call(403, alertsOnly, "GET", alertSpanPath, nil, nil)
	e := f.api.routePerms["GET /api/v1/agent-tracing/spans/:span_id/integrity-alerts"]
	assert.Equal(t, authz.Read("traces"), e.perm)

	// As with tracing off.
	f.api.service.AgentTracing = &stoppedTracing{}
	both := f.reader("both", "agent-integrity:read", "traces:read")
	_, body = f.links(both, "1")
	assert.NotContains(t, body, `"trace_`)
	assert.NotContains(t, body, `"agent_s`)
	f.call(503, both, "GET", alertSpanPath, nil, nil)
}

func TestIntegrityTraceLinks_Community(t *testing.T) {
	if config.IsEnterprise() {
		t.Skip("for Community Edition")
	}
	api, admin, _ := setupAuthzAPI(t)
	w := apitest.PerformAuthRequest(api.router, "GET", "/api/v1"+alertSpanPath, nil, admin.APIKey)
	assert.Equal(t, 402, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
}
