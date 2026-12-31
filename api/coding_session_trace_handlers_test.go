package api

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// stoppedTracing is the Enterprise service while tracing is off.
type stoppedTracing struct{ recordingTracing }

func (*stoppedTracing) Running() bool { return false }

type traceLinkFixture struct {
	*workspaceFixture
	t          *testing.T
	app        *models.App
	main, sub  models.WorkUnit
	calls      []models.LLMChatRecord // of main, then sub's
	both, only authz.Grants           // only: analytics
}

// newTraceLinkFixture has the sessions of codingSessionCalls. Their calls are
// logged with the span ids 1 to 4, which have no spans yet.
func newTraceLinkFixture(t *testing.T) *traceLinkFixture {
	t.Helper()
	return traceLinkFixtureOf(t, newWorkspaceFixture(t))
}

func traceLinkFixtureOf(t *testing.T, w *workspaceFixture) *traceLinkFixture {
	t.Helper()
	f := &traceLinkFixture{workspaceFixture: w, t: t,
		both: authz.GlobalGrants(authz.NewSet(authz.Read("analytics"), authz.Read("traces"))),
		only: authz.GlobalGrants(authz.NewSet(authz.Read("analytics")))}
	f.app, _ = codingSessionCalls(t, f.workspaceFixture, time.Now().UTC().Truncate(time.Second).Add(-time.Hour))
	f.api.service.AgentTracing = &recordingTracing{}
	f.api.service.AgentTraceRetention = 30 * 24 * time.Hour
	require.NoError(t, f.db.First(&f.main, "external_key = 'main' AND user_id <> 0").Error)
	require.NoError(t, f.db.First(&f.sub, "external_key = 'sub'").Error)
	require.NoError(t, f.db.Order("id").Limit(3).Find(&f.calls).Error)
	for i, r := range f.calls {
		require.NoError(t, f.db.Create(&models.ProxyLog{AppID: f.app.ID, RequestID: r.RequestID, TraceSpanID: fmt.Sprintf("%016x", i+1), TimeStamp: r.TimeStamp}).Error)
	}
	return f
}

// trace gives the calls whose span ids are named a span in testSessionID.
func (f *traceLinkFixture) trace(spans ...int) {
	now := time.Now().UTC()
	require.NoError(f.t, f.db.Create(&models.AgentTraceSession{ID: testSessionID, AppID: f.app.ID, Source: "declared", Status: "active", EndUser: "alias",
		StartedAt: now, LastActivityAt: now, ContentMode: "off", RetentionUntil: now.Add(time.Hour)}).Error)
	for _, n := range spans {
		id, _ := hex.DecodeString(fmt.Sprintf("%016x", n))
		require.NoError(f.t, f.db.Create(&models.AgentTraceSpan{AppID: f.app.ID, SpanID: id, TraceID: make([]byte, 16), SessionID: testSessionID,
			Kind: "llm", Name: "chat", StartTime: now.Add(time.Duration(n) * time.Second), Status: "ok", ContentState: "off"}).Error)
	}
}

func (f *traceLinkFixture) get(h gin.HandlerFunc, g authz.Grants, params gin.Params, query string, out any) (int, string) {
	f.t.Helper()
	c, w := f.ctx(&g, query)
	c.Params = params
	h(c)
	if w.Code == http.StatusOK {
		require.NoError(f.t, json.Unmarshal(w.Body.Bytes(), out), w.Body.String())
	}
	return w.Code, w.Body.String()
}

func (f *traceLinkFixture) id(unit uint) gin.Params {
	return gin.Params{{Key: "id", Value: uintStr(unit)}}
}

func (f *traceLinkFixture) callList(g authz.Grants) ([]CodingSessionCall, string) {
	f.t.Helper()
	var out CodingSessionCallList
	code, body := f.get(f.api.listCodingSessionCalls, g, f.id(f.main.ID), "", &out)
	require.Equal(f.t, http.StatusOK, code, body)
	require.Len(f.t, out.Data, 3)
	return out.Data, body
}

func (f *traceLinkFixture) traces() CodingSessionTraceList {
	f.t.Helper()
	var out CodingSessionTraceList
	code, body := f.get(f.api.listCodingSessionTraces, f.both, f.id(f.main.ID), "", &out)
	require.Equal(f.t, http.StatusOK, code, body)
	return out
}

func TestTraceLinks(t *testing.T) {
	f := newTraceLinkFixture(t)
	f.trace(1, 3)

	calls, _ := f.callList(f.both)
	assert.Equal(t, testSessionID, calls[0].TraceSessionID)
	assert.Equal(t, "0000000000000001", calls[0].TraceSpanID)
	assert.Empty(t, calls[0].TraceMissingReason)
	assert.Empty(t, calls[1].TraceSessionID)
	assert.Equal(t, agenttracing.TraceUnavailable, calls[1].TraceMissingReason)
	assert.Equal(t, "0000000000000003", calls[2].TraceSpanID, "the sub-agent's")

	traces := f.traces()
	require.Len(t, traces.Data, 1)
	assert.EqualValues(t, 1, traces.Meta.TotalCount)
	assert.Equal(t, [2]int{1, 100}, [2]int{traces.Meta.Page, traces.Meta.PageSize})
	assert.Empty(t, traces.MissingReason)
	assert.Equal(t, testSessionID, traces.Data[0].TraceSessionID)
	assert.EqualValues(t, 2, traces.Data[0].Calls)
	assert.Equal(t, "0000000000000001", traces.Data[0].FirstSpanID)

	var sessions AgentTraceCodingSessionList
	code, body := f.get(f.api.listAgentTraceCodingSessions, f.both, gin.Params{{Key: "session_id", Value: testSessionID}}, "", &sessions)
	require.Equal(t, http.StatusOK, code, body)
	require.Len(t, sessions.Data, 2)
	assert.EqualValues(t, 2, sessions.Meta.TotalCount)
	assert.Equal(t, f.sub.ID, sessions.Data[0].ID)
	assert.Equal(t, f.main.ID, *sessions.Data[0].ParentID)
	assert.Equal(t, f.main.ID, sessions.Data[1].ID)
	assert.Equal(t, f.calls[0].ID, sessions.Data[1].FirstCallID)
	assert.Equal(t, "acme_bot", sessions.Data[1].AgentType, "as the catalog lists it")
	assert.NotContains(t, body, "Dev", "the link names nobody")

	var span AgentSpanCallList
	params := gin.Params{{Key: "span_id", Value: "0000000000000001"}}
	code, body = f.get(f.api.listAgentSpanCalls, f.both, params, "app_id="+uintStr(f.app.ID), &span)
	require.Equal(t, http.StatusOK, code, body)
	require.Len(t, span.Data, 1)
	assert.Equal(t, f.calls[0].ID, span.Data[0].ID)
	assert.Equal(t, f.main.ID, *span.Data[0].CodingSessionID)
	assert.True(t, span.Data[0].Last)

	// Another attempt of the same call: only the latest is the last.
	again := f.calls[0]
	again.ID, again.TimeStamp = 0, again.TimeStamp.Add(time.Second)
	require.NoError(t, f.db.Create(&again).Error)
	_, _ = f.get(f.api.listAgentSpanCalls, f.both, params, "app_id="+uintStr(f.app.ID), &span)
	require.Len(t, span.Data, 2)
	assert.False(t, span.Data[0].Last)
	assert.Equal(t, again.ID, span.Data[1].ID)
	assert.True(t, span.Data[1].Last)
	assert.EqualValues(t, 2, span.TotalCount)

	// More than one answer has: the latest 100 of 102.
	more := make([]models.LLMChatRecord, 100)
	for i := range more {
		more[i] = again
		more[i].ID, more[i].TimeStamp = 0, again.TimeStamp.Add(time.Duration(i+1)*time.Second)
	}
	require.NoError(t, f.db.Create(&more).Error)
	_, _ = f.get(f.api.listAgentSpanCalls, f.both, params, "app_id="+uintStr(f.app.ID), &span)
	require.Len(t, span.Data, 100)
	assert.EqualValues(t, 102, span.TotalCount)
	assert.Equal(t, more[0].ID, span.Data[0].ID)
	assert.Equal(t, more[99].ID, span.Data[99].ID)

	for query, want := range map[string]int{"app_id=9999": http.StatusNotFound, "": http.StatusBadRequest} {
		code, _ = f.get(f.api.listAgentSpanCalls, f.both, params, query, nil)
		assert.Equal(t, want, code, query)
	}
	code, _ = f.get(f.api.listAgentTraceCodingSessions, f.both, gin.Params{{Key: "session_id", Value: "0192a4c8-7f00-7000-8000-00000000cccc"}}, "", nil)
	assert.Equal(t, http.StatusNotFound, code)
	code, _ = f.get(f.api.listCodingSessionTraces, f.both, f.id(9999), "", nil)
	assert.Equal(t, http.StatusNotFound, code)
}

func TestTraceLinks_Pages(t *testing.T) {
	f := newTraceLinkFixture(t)
	f.trace(1, 2, 3)
	// The second call is in another trace, a newer one.
	const newer = "0192a4c8-7f00-7000-8000-00000000dddd"
	var sess models.AgentTraceSession
	require.NoError(t, f.db.Where("id = ?", testSessionID).Take(&sess).Error)
	sess.ID, sess.StartedAt = newer, sess.StartedAt.Add(time.Minute)
	require.NoError(t, f.db.Create(&sess).Error)
	require.NoError(t, f.db.Exec("UPDATE agent_trace_spans SET session_id = ? WHERE span_id = ?", newer, []byte{0, 0, 0, 0, 0, 0, 0, 2}).Error)
	for page, want := range map[int]string{1: newer, 2: testSessionID, 3: ""} {
		var out CodingSessionTraceList
		code, body := f.get(f.api.listCodingSessionTraces, f.both, f.id(f.main.ID), fmt.Sprintf("page=%d&page_size=1", page), &out)
		require.Equal(t, http.StatusOK, code, body)
		assert.EqualValues(t, 2, out.Meta.TotalCount)
		assert.Equal(t, [2]int{page, 1}, [2]int{out.Meta.Page, out.Meta.PageSize})
		assert.Empty(t, out.MissingReason, "it has traces, also after the last page")
		if want == "" {
			assert.Equal(t, []CodingSessionTrace{}, out.Data)
		} else if assert.Len(t, out.Data, 1) {
			assert.Equal(t, want, out.Data[0].TraceSessionID)
		}
	}

	session := gin.Params{{Key: "session_id", Value: testSessionID}}
	for page, want := range map[int]uint{1: f.sub.ID, 2: f.main.ID, 3: 0} {
		var out AgentTraceCodingSessionList
		code, body := f.get(f.api.listAgentTraceCodingSessions, f.both, session, fmt.Sprintf("page=%d&page_size=1", page), &out)
		require.Equal(t, http.StatusOK, code, body)
		assert.EqualValues(t, 2, out.Meta.TotalCount)
		assert.Equal(t, [2]int{page, 1}, [2]int{out.Meta.Page, out.Meta.PageSize})
		if want == 0 {
			assert.Equal(t, []AgentTraceCodingSession{}, out.Data)
		} else if assert.Len(t, out.Data, 1) {
			assert.Equal(t, want, out.Data[0].ID)
		}
	}

	for _, query := range []string{"page=0", "page=x", "page_size=0", "page_size=101"} {
		code, _ := f.get(f.api.listCodingSessionTraces, f.both, f.id(f.main.ID), query, nil)
		assert.Equal(t, http.StatusBadRequest, code, query)
		code, _ = f.get(f.api.listAgentTraceCodingSessions, f.both, session, query, nil)
		assert.Equal(t, http.StatusBadRequest, code, query)
	}
}

// A viewer of other Apps gets what there is without the trace.
func TestTraceLinks_ViewerOfOtherApps(t *testing.T) {
	f := newTraceLinkFixture(t)
	f.trace(1, 2, 3)
	links, ctx, other := f.api.traceLinks(), t.Context(), agenttracing.Viewer{AppIDs: []uint{f.app.ID + 1}}
	_, _, err := links.CodingSessions(ctx, other, testSessionID, 0, 10)
	assert.ErrorIs(t, err, agenttracing.ErrNotFound)
	_, err = links.SpanCalls(ctx, other, f.app.ID, []byte{0, 0, 0, 0, 0, 0, 0, 1}, 10)
	assert.ErrorIs(t, err, agenttracing.ErrNotFound)
	rows, total, missing, err := links.SessionTraces(ctx, other, f.main.ID, 0, 10)
	require.NoError(t, err)
	assert.Empty(t, rows)
	assert.Zero(t, total)
	assert.Equal(t, agenttracing.TraceUnavailable, missing)
	calls, err := links.CallTraces(ctx, other, map[uint]time.Time{f.calls[0].ID: f.calls[0].TimeStamp})
	require.NoError(t, err)
	assert.Equal(t, map[uint]agenttracing.CallTrace{f.calls[0].ID: {Missing: agenttracing.TraceUnavailable}}, calls)
}

func TestTraceLinks_MissingReasons(t *testing.T) {
	f := newTraceLinkFixture(t)
	reasons := func() (out []agenttracing.TraceMissingReason) {
		calls, _ := f.callList(f.both)
		for _, c := range calls {
			assert.Empty(t, c.TraceSpanID)
			out = append(out, c.TraceMissingReason)
		}
		return out
	}
	expect := func(session agenttracing.TraceMissingReason, calls ...agenttracing.TraceMissingReason) {
		t.Helper()
		assert.Equal(t, calls, reasons())
		tr := f.traces()
		assert.Equal(t, []CodingSessionTrace{}, tr.Data)
		assert.Equal(t, session, tr.MissingReason)
	}
	// A step without a span, inside the retention.
	expect(agenttracing.TraceUnavailable, agenttracing.TraceUnavailable, agenttracing.TraceUnavailable, agenttracing.TraceUnavailable)
	// Older than it.
	f.api.service.AgentTraceRetention = time.Minute
	expect(agenttracing.TraceExpired, agenttracing.TraceExpired, agenttracing.TraceExpired, agenttracing.TraceExpired)
	// The log is gone: as old, and then not.
	require.NoError(t, f.db.Unscoped().Where("trace_span_id = ?", "0000000000000001").Delete(&models.ProxyLog{}).Error)
	expect(agenttracing.TraceExpired, agenttracing.TraceExpired, agenttracing.TraceExpired, agenttracing.TraceExpired)
	f.api.service.AgentTraceRetention = 30 * 24 * time.Hour
	expect(agenttracing.TraceUnavailable, agenttracing.TraceUnavailable, agenttracing.TraceUnavailable, agenttracing.TraceUnavailable)
	// The log says so, however old the call is.
	f.api.service.AgentTraceRetention = time.Minute
	require.NoError(t, f.db.Model(&models.ProxyLog{}).Where("1 = 1").Update("trace_span_id", "").Error)
	expect(agenttracing.TraceUnavailable, agenttracing.TraceExpired, agenttracing.TraceNotTraced, agenttracing.TraceNotTraced)
	require.NoError(t, f.db.Create(&models.ProxyLog{AppID: f.app.ID, RequestID: f.calls[0].RequestID}).Error)
	expect(agenttracing.TraceNotTraced, agenttracing.TraceNotTraced, agenttracing.TraceNotTraced, agenttracing.TraceNotTraced)
}

func TestTraceLinks_NeedBothPermissions(t *testing.T) {
	f := newTraceLinkFixture(t)
	f.trace(1, 2, 3)
	tracesOnly := authz.GlobalGrants(authz.NewSet(authz.Read("traces")))
	session, span := gin.Params{{Key: "session_id", Value: testSessionID}}, gin.Params{{Key: "span_id", Value: "0000000000000001"}}
	for _, c := range []struct {
		h       gin.HandlerFunc
		params  gin.Params
		grants  authz.Grants
		missing string
	}{
		{f.api.listCodingSessionTraces, f.id(f.main.ID), f.only, "traces:read"},
		{f.api.listAgentTraceCodingSessions, session, tracesOnly, "analytics:read"},
		{f.api.listAgentSpanCalls, span, tracesOnly, "analytics:read"},
	} {
		code, body := f.get(c.h, c.grants, c.params, "app_id="+uintStr(f.app.ID), nil)
		assert.Equal(t, http.StatusForbidden, code)
		assert.Contains(t, body, c.missing)
		assert.NotContains(t, body, testSessionID)
	}
	_, body := f.callList(f.only)
	assert.NotContains(t, body, `"trace_`)

	// The routes check the other permission.
	for key, want := range map[string]authz.Permission{
		"GET /api/v1/analytics/coding-sessions/:id/traces":               authz.Read("analytics"),
		"GET /api/v1/agent-tracing/sessions/:session_id/coding-sessions": authz.Read("traces"),
		"GET /api/v1/agent-tracing/spans/:span_id/coding-calls":          authz.Read("traces"),
	} {
		e, ok := f.api.routePerms[key]
		require.True(t, ok, key)
		assert.Equal(t, want, e.perm, key)
	}
}

// With tracing off and in Community Edition, the list of calls is as it was
// and costs no query more.
func TestTraceLinks_TracingOffAndCommunity(t *testing.T) {
	f := newTraceLinkFixture(t)
	f.trace(1, 2, 3)
	_, want := f.callList(f.only)
	n := countQueries(t, f.db)
	f.callList(f.only)
	base := n()
	session, span := gin.Params{{Key: "session_id", Value: testSessionID}}, gin.Params{{Key: "span_id", Value: "0000000000000001"}}
	check := func(name string, traces, others int) {
		n()
		_, got := f.callList(f.both)
		assert.Equal(t, base, n(), name)
		assert.JSONEq(t, want, got, name)
		var list CodingSessionTraceList
		code, _ := f.get(f.api.listCodingSessionTraces, f.both, f.id(f.main.ID), "", &list)
		assert.Equal(t, traces, code, name)
		if code == http.StatusOK {
			assert.Equal(t, CodingSessionTraceList{Data: []CodingSessionTrace{}, Meta: CodingSessionPageMeta{Page: 1, PageSize: 100}, MissingReason: agenttracing.TraceOff}, list, name)
		}
		code, _ = f.get(f.api.listAgentTraceCodingSessions, f.both, session, "", nil)
		assert.Equal(t, others, code, name)
		code, _ = f.get(f.api.listAgentSpanCalls, f.both, span, "app_id="+uintStr(f.app.ID), nil)
		assert.Equal(t, others, code, name)
	}
	f.api.service.AgentTracing = &stoppedTracing{}
	check("off", http.StatusOK, http.StatusServiceUnavailable)
	if !agenttracing.IsEnterpriseAvailable() {
		f.api.service.AgentTracing = nil
		check("community", http.StatusPaymentRequired, http.StatusPaymentRequired)
	}
}

// The list of calls does not need the traces.
func TestTraceLinks_CallsWithoutReadableTraces(t *testing.T) {
	f := newTraceLinkFixture(t)
	want, _ := f.callList(f.only)
	require.Len(t, want, 3)
	require.NoError(t, f.db.Exec("DROP TABLE agent_trace_spans").Error)
	got, _ := f.callList(f.both)
	for i := range want {
		want[i].TraceMissingReason = agenttracing.TraceUnavailable
	}
	assert.Equal(t, want, got)
}

func TestTraceLinks_QueriesDoNotGrowWithTheCalls(t *testing.T) {
	f := newTraceLinkFixture(t)
	f.trace(1, 2, 3)
	n := countQueries(t, f.db)
	f.callList(f.both)
	few := n()
	for i := 4; i <= 110; i++ {
		rec := f.calls[0]
		rec.ID, rec.RequestID = 0, fmt.Sprint("more-", i)
		require.NoError(t, f.db.Create(&rec).Error)
		require.NoError(t, f.db.Create(&models.ProxyLog{AppID: f.app.ID, RequestID: rec.RequestID, TraceSpanID: fmt.Sprintf("%016x", i%3+1)}).Error)
	}
	n()
	var out CodingSessionCallList
	code, body := f.get(f.api.listCodingSessionCalls, f.both, f.id(f.main.ID), "page_size=100", &out)
	require.Equal(t, http.StatusOK, code, body)
	require.Len(t, out.Data, 100)
	for _, c := range out.Data {
		assert.NotEmpty(t, c.TraceSpanID)
	}
	assert.Equal(t, few, n())
}

// countQueries returns the number of queries since it was last called.
func countQueries(t *testing.T, db *gorm.DB) func() int {
	t.Helper()
	n := 0
	count := func(*gorm.DB) { n++ }
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:count", count))
	require.NoError(t, db.Callback().Row().Before("gorm:row").Register("test:count", count))
	return func() int { was := n; n = 0; return was }
}

// The links are not cached, like the other reads of agent tracing.
func TestTraceLinks_NoStore(t *testing.T) {
	api, admin, _ := setupAuthzAPI(t)
	for _, path := range []string{"/analytics/coding-sessions/1/traces", "/analytics/coding-sessions/1/calls", "/agent-tracing/sessions/" + testSessionID + "/coding-sessions",
		"/agent-tracing/spans/0000000000000001/coding-calls?app_id=1", "/agent-tracing/spans/0000000000000001/context-cost?app_id=1"} {
		w := apitest.PerformAuthRequest(api.router, "GET", "/api/v1"+path, nil, admin.APIKey)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"), path)
		assert.NotEqual(t, http.StatusForbidden, w.Code, path)
	}
}
