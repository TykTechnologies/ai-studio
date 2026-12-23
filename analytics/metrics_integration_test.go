package analytics

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// scrapeMetrics fetches the Prometheus exposition text from the metrics handler.
func scrapeMetrics(t *testing.T) string {
	t.Helper()
	h := metrics.Handler()
	if h == nil {
		t.Fatal("metrics handler is nil — Init() not called")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from /metrics, got %d", rec.Code)
	}
	b, err := io.ReadAll(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRecordProxyLog_EmitsRequestMetric(t *testing.T) {
	metrics.Init()

	// Reset global handler so RecordProxyLog doesn't try to write to a non-existent DB
	handlerMu.Lock()
	oldHandler := globalHandler
	globalHandler = nil
	handlerMu.Unlock()
	defer func() {
		handlerMu.Lock()
		globalHandler = oldHandler
		handlerMu.Unlock()
	}()

	log := &models.ProxyLog{
		AppID:        42,
		UserID:       1,
		TimeStamp:    time.Now(),
		Vendor:       "openai",
		ModelName:    "gpt-4o",
		ResponseCode: 200,
	}

	RecordProxyLog(context.Background(), log)

	body := scrapeMetrics(t)

	if !strings.Contains(body, "aistudio_llm_requests_total") {
		t.Fatal("RecordProxyLog did not emit aistudio_llm_requests_total")
	}
	if !strings.Contains(body, `vendor="openai"`) {
		t.Error("missing vendor label from ProxyLog")
	}
	if !strings.Contains(body, `model="gpt-4o"`) {
		t.Error("missing model label from ProxyLog.ModelName")
	}
	if !strings.Contains(body, `app_id="42"`) {
		t.Error("missing app_id label from ProxyLog.AppID")
	}
	if !strings.Contains(body, `status_code="200"`) {
		t.Error("missing status_code label from ProxyLog.ResponseCode")
	}
}

func TestRecordProxyLog_EmptyModelName(t *testing.T) {
	metrics.Init()

	handlerMu.Lock()
	oldHandler := globalHandler
	globalHandler = nil
	handlerMu.Unlock()
	defer func() {
		handlerMu.Lock()
		globalHandler = oldHandler
		handlerMu.Unlock()
	}()

	// ProxyLog with no ModelName (legacy data)
	log := &models.ProxyLog{
		AppID:        1,
		Vendor:       "anthropic",
		ResponseCode: 500,
	}

	RecordProxyLog(context.Background(), log)

	body := scrapeMetrics(t)
	// Should still emit the metric, just with empty model
	if !strings.Contains(body, `vendor="anthropic"`) {
		t.Error("missing vendor label for empty-model ProxyLog")
	}
}

func TestRecordChatRecord_EmitsTokenAndCostMetrics(t *testing.T) {
	metrics.Init()

	handlerMu.Lock()
	oldHandler := globalHandler
	globalHandler = nil
	handlerMu.Unlock()
	defer func() {
		handlerMu.Lock()
		globalHandler = oldHandler
		handlerMu.Unlock()
	}()

	record := &models.LLMChatRecord{
		Name:                   "claude-3-opus",
		Vendor:                 "anthropic",
		AppID:                  7,
		PromptTokens:           1000,
		ResponseTokens:         500,
		CacheReadPromptTokens:  200,
		CacheWritePromptTokens: 100,
		Cost:                   325.0, // stored as dollars * 10000
		TotalTimeMS:            2500,
	}

	RecordChatRecord(context.Background(), record)

	body := scrapeMetrics(t)

	// Verify token metrics
	if !strings.Contains(body, "aistudio_llm_tokens_total") {
		t.Fatal("RecordChatRecord did not emit aistudio_llm_tokens_total")
	}

	// Check all four token types are present with the right vendor/model
	for _, tokenType := range []string{"prompt", "completion", "cache_read", "cache_write"} {
		if !strings.Contains(body, `type="`+tokenType+`"`) {
			t.Errorf("missing token type %q", tokenType)
		}
	}

	if !strings.Contains(body, `vendor="anthropic"`) {
		t.Error("missing vendor label on token metrics")
	}
	if !strings.Contains(body, `model="claude-3-opus"`) {
		t.Error("missing model label on token metrics")
	}

	// Verify cost metric
	if !strings.Contains(body, "aistudio_llm_cost_total") {
		t.Error("RecordChatRecord did not emit aistudio_llm_cost_total")
	}
	if !strings.Contains(body, `app_id="7"`) {
		t.Error("missing app_id label on cost metric")
	}
}

func TestRecordChatRecord_ZeroTokensNotEmitted(t *testing.T) {
	metrics.Init()

	handlerMu.Lock()
	oldHandler := globalHandler
	globalHandler = nil
	handlerMu.Unlock()
	defer func() {
		handlerMu.Lock()
		globalHandler = oldHandler
		handlerMu.Unlock()
	}()

	// Record with zero cache tokens — should not emit cache_read/cache_write
	record := &models.LLMChatRecord{
		Name:                   "zero-cache-model",
		Vendor:                 "zero-cache-vendor",
		AppID:                  99,
		PromptTokens:           100,
		ResponseTokens:         50,
		CacheReadPromptTokens:  0,
		CacheWritePromptTokens: 0,
		Cost:                   0, // zero cost should also be skipped
	}

	RecordChatRecord(context.Background(), record)

	body := scrapeMetrics(t)

	// prompt and completion should be emitted
	if !strings.Contains(body, `vendor="zero-cache-vendor"`) {
		t.Error("expected vendor label for non-zero token record")
	}

	// Zero cost should not appear for this specific app_id
	// (other tests may have added cost metrics, so check specifically for this app)
	lines := strings.Split(body, "\n")
	for _, line := range lines {
		if strings.Contains(line, "aistudio_llm_cost_total") &&
			strings.Contains(line, `app_id="99"`) {
			t.Error("zero cost should not emit aistudio_llm_cost_total")
		}
	}
}

func TestRecordToolCall_EmitsToolMetrics(t *testing.T) {
	metrics.Init()

	handlerMu.Lock()
	oldHandler := globalHandler
	globalHandler = nil
	handlerMu.Unlock()
	defer func() {
		handlerMu.Lock()
		globalHandler = oldHandler
		handlerMu.Unlock()
	}()

	RecordToolCall(context.Background(), "weather_api", time.Now(), 350, 5)

	body := scrapeMetrics(t)

	// Verify tool call counter
	if !strings.Contains(body, "aistudio_tool_calls_total") {
		t.Fatal("RecordToolCall did not emit aistudio_tool_calls_total")
	}
	if !strings.Contains(body, `tool_name="weather_api"`) {
		t.Error("missing tool_name label")
	}

	// Verify tool duration histogram
	if !strings.Contains(body, "aistudio_tool_execution_duration_seconds") {
		t.Fatal("RecordToolCall did not emit aistudio_tool_execution_duration_seconds")
	}
}

func TestRecordToolCall_DurationConversion(t *testing.T) {
	metrics.Init()

	handlerMu.Lock()
	oldHandler := globalHandler
	globalHandler = nil
	handlerMu.Unlock()
	defer func() {
		handlerMu.Lock()
		globalHandler = oldHandler
		handlerMu.Unlock()
	}()

	// 2500ms = 2.5 seconds. Should land in the 5s bucket.
	RecordToolCall(context.Background(), "slow_tool", time.Now(), 2500, 10)

	body := scrapeMetrics(t)

	// The histogram should record an observation. Check that the _count is at least 1.
	if !strings.Contains(body, "aistudio_tool_execution_duration_seconds_count") {
		t.Error("missing histogram count for tool duration")
	}
}

func TestRecordProxyLog_WithNilGlobalHandler(t *testing.T) {
	// Ensure metrics are still emitted even when globalHandler is nil
	// (which is the case when analytics DB is not initialized)
	metrics.Init()

	handlerMu.Lock()
	globalHandler = nil
	handlerMu.Unlock()

	log := &models.ProxyLog{
		AppID:        1,
		Vendor:       "nil-handler-vendor",
		ModelName:    "nil-handler-model",
		ResponseCode: 200,
	}

	// Should not panic and should still emit metrics
	RecordProxyLog(context.Background(), log)

	body := scrapeMetrics(t)
	if !strings.Contains(body, `vendor="nil-handler-vendor"`) {
		t.Error("metrics not emitted when globalHandler is nil")
	}
}

func TestRecordChatRecord_WithActiveHandler(t *testing.T) {
	// Verify that metrics are emitted alongside the database handler.
	// We use a mock handler to avoid needing a real DB.
	metrics.Init()

	var capturedRecord *models.LLMChatRecord
	mock := &mockHandler{
		onRecordChatRecord: func(r *models.LLMChatRecord) {
			capturedRecord = r
		},
	}

	handlerMu.Lock()
	oldHandler := globalHandler
	globalHandler = mock
	handlerMu.Unlock()
	defer func() {
		handlerMu.Lock()
		globalHandler = oldHandler
		handlerMu.Unlock()
	}()

	record := &models.LLMChatRecord{
		Name:           "dual-path-model",
		Vendor:         "dual-path-vendor",
		AppID:          55,
		PromptTokens:   200,
		ResponseTokens: 100,
		Cost:           50.0,
	}

	RecordChatRecord(context.Background(), record)

	// Verify the DB handler received the record
	if capturedRecord == nil {
		t.Fatal("mock handler did not receive the chat record")
	}
	if capturedRecord.Name != "dual-path-model" {
		t.Errorf("expected model dual-path-model, got %s", capturedRecord.Name)
	}

	// Verify metrics were also emitted
	body := scrapeMetrics(t)
	if !strings.Contains(body, `vendor="dual-path-vendor"`) {
		t.Error("metrics not emitted alongside DB handler")
	}
}

// mockHandler implements AnalyticsHandler for testing dual-path behavior
type mockHandler struct {
	onRecordChatRecord       func(*models.LLMChatRecord)
	onRecordComplianceEvents func([]*models.ComplianceEvent)
}

func (m *mockHandler) RecordChatRecord(_ context.Context, record *models.LLMChatRecord) {
	if m.onRecordChatRecord != nil {
		m.onRecordChatRecord(record)
	}
}
func (m *mockHandler) RecordChatLogEntry(_ context.Context, log *models.LLMChatLogEntry)       {}
func (m *mockHandler) RecordProxyLog(_ context.Context, log *models.ProxyLog)                  {}
func (m *mockHandler) RecordToolCall(_ context.Context, name string, t time.Time, execTime int, toolID uint) {}
func (m *mockHandler) SetAsGlobalHandler()                                                     {}
func (m *mockHandler) RecordChatRecordsBatch(_ context.Context, records []*models.LLMChatRecord)  {}
func (m *mockHandler) RecordProxyLogsBatch(_ context.Context, logs []*models.ProxyLog)           {}
func (m *mockHandler) RecordComplianceEvents(_ context.Context, events []*models.ComplianceEvent) {
	if m.onRecordComplianceEvents != nil {
		m.onRecordComplianceEvents(events)
	}
}

// Verify mockHandler satisfies the interface at compile time.
var _ AnalyticsHandler = (*mockHandler)(nil)

func TestRecordComplianceEvents_WithActiveHandler(t *testing.T) {
	metrics.Init()

	var capturedEvents []*models.ComplianceEvent
	mock := &mockHandler{
		onRecordComplianceEvents: func(events []*models.ComplianceEvent) {
			capturedEvents = events
		},
	}

	handlerMu.Lock()
	oldHandler := globalHandler
	globalHandler = mock
	handlerMu.Unlock()
	defer func() {
		handlerMu.Lock()
		globalHandler = oldHandler
		handlerMu.Unlock()
	}()

	events := []*models.ComplianceEvent{
		{
			AppID:       10,
			UserID:      5,
			LLMID:       3,
			FilterName:  "pii-filter",
			FilterScope: "proxy_request",
			EventType:   "pii_redacted",
			Severity:    "warning",
			Description: "SSN redacted",
			Vendor:      "openai",
			ModelName:   "gpt-4",
			TimeStamp:   time.Now(),
		},
		{
			AppID:       10,
			UserID:      5,
			LLMID:       3,
			FilterName:  "pii-filter",
			FilterScope: "proxy_request",
			EventType:   "email_detected",
			Severity:    "info",
			Description: "Email address found",
			Vendor:      "openai",
			ModelName:   "gpt-4",
			TimeStamp:   time.Now(),
		},
	}

	RecordComplianceEvents(context.Background(), events)

	// Verify the handler received the events
	if capturedEvents == nil {
		t.Fatal("mock handler did not receive compliance events")
	}
	if len(capturedEvents) != 2 {
		t.Fatalf("expected 2 events, got %d", len(capturedEvents))
	}
	if capturedEvents[0].EventType != "pii_redacted" {
		t.Errorf("expected event type pii_redacted, got %s", capturedEvents[0].EventType)
	}
	if capturedEvents[0].FilterName != "pii-filter" {
		t.Errorf("expected filter name pii-filter, got %s", capturedEvents[0].FilterName)
	}
	if capturedEvents[1].EventType != "email_detected" {
		t.Errorf("expected event type email_detected, got %s", capturedEvents[1].EventType)
	}

	// Verify metrics were emitted
	body := scrapeMetrics(t)
	if !strings.Contains(body, `aistudio_compliance_events_total`) {
		t.Error("aistudio_compliance_events_total metric not emitted")
	}
	if !strings.Contains(body, `event_type="pii_redacted"`) {
		t.Error("metric with event_type=pii_redacted not found")
	}
	if !strings.Contains(body, `filter_name="pii-filter"`) {
		t.Error("metric with filter_name=pii-filter not found")
	}
}

func TestRecordComplianceEvents_EmptySlice(t *testing.T) {
	// Should be a no-op, not panic
	RecordComplianceEvents(context.Background(), nil)
	RecordComplianceEvents(context.Background(), []*models.ComplianceEvent{})
}

func TestMetricsWithoutInit(t *testing.T) {
	// When metrics.Init() is not called, analytics functions should still work
	// (just no metrics emitted). This tests the guard in the analytics layer.
	ResetHandler()

	// Temporarily disable metrics to test the no-op path
	// (other tests in this package may have called Init())
	// We test this indirectly: if Init was called, the calls are safe.
	// If not, the initialized guard in metrics package prevents nil dereference.

	log := &models.ProxyLog{
		AppID:        1,
		Vendor:       "test",
		ResponseCode: 200,
	}

	// Should not panic regardless of metrics initialization state
	ctx := context.Background()
	RecordProxyLog(ctx, log)
	RecordChatRecord(ctx, &models.LLMChatRecord{Vendor: "test", Name: "model"})
	RecordToolCall(ctx, "tool", time.Now(), 100, 1)

	// Batch operations should also not panic
	RecordChatRecordsBatch(ctx, []*models.LLMChatRecord{{Vendor: "test"}})
	RecordProxyLogsBatch(ctx, []*models.ProxyLog{{Vendor: "test"}})
}

func TestRecordChatRecord_DecisionQuestionsOnlyForAnsweredCalls(t *testing.T) {
	metrics.Init()

	handlerMu.Lock()
	oldHandler := globalHandler
	globalHandler = nil
	handlerMu.Unlock()
	defer func() {
		handlerMu.Lock()
		globalHandler = oldHandler
		handlerMu.Unlock()
	}()

	// Answered: two questions answered, one refused.
	RecordChatRecord(context.Background(), &models.LLMChatRecord{
		Name: "jev-1.13.0", Vendor: "systemone", AppID: 7,
		RequestKind: models.DecisionRequest, Choices: 2, DecisionRefusals: 1,
		PromptTokens: 40,
	})
	// Failed: the upstream rejected the call, so the model name is the
	// caller's and must not become a label.
	RecordChatRecord(context.Background(), &models.LLMChatRecord{
		Name: "caller-invented-model-8f3a", Vendor: "systemone", AppID: 7,
		RequestKind: models.DecisionRequest,
	})

	body := scrapeMetrics(t)
	var answered, refused bool
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "aistudio_decision_questions_total") {
			continue
		}
		if strings.Contains(line, "caller-invented-model-8f3a") {
			t.Errorf("failed decision call created a series: %s", line)
		}
		if strings.Contains(line, `model="jev-1.13.0"`) {
			answered = answered || strings.Contains(line, `outcome="answered"`)
			refused = refused || strings.Contains(line, `outcome="refused"`)
		}
	}
	if !answered || !refused {
		t.Errorf("answered call: want answered and refused series, got answered=%v refused=%v", answered, refused)
	}
}

// seriesOf are the series with name as a label in a scrape, without their
// values.
func seriesOf(body, name string) (out []string) {
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "#") || !strings.Contains(line, `="`+name+`"`) {
			continue
		}
		out = append(out, line[:strings.LastIndex(line, " ")])
	}
	sort.Strings(out)
	return out
}

// Agents' tokens are counted by agent type and request class on a metric of
// their own. Every other metric has the same series with and without them,
// and no id or value a client makes up is a label.
func TestAgentTokenMetric(t *testing.T) {
	metrics.Init()
	SetHandler(&mockHandler{})
	t.Cleanup(ResetHandler)

	call := func(class string) *agentident.Call {
		return &agentident.Call{Agent: "opencode", SessionID: "ses_sessionid", TurnID: "turnid", ParentSessionID: "ses_parentid",
			SubagentID: "subagentid", ParentSubagentID: "parentsubagentid", RequestClass: class, Autonomy: agentident.AutonomyAutonomous}
	}
	agent := func(id string, source authidentity.AgentTypeSource, c *agentident.Call) context.Context {
		ctx := agentCtx("ses_sessionid", c)
		authidentity.From(ctx).AgentType = &authidentity.AgentType{ID: id, Version: "9.8.7", Source: source}
		return ctx
	}
	// The vendor, which the agent metric has, tells the cases apart.
	record := func(ctx context.Context, name string) {
		RecordExchange(ctx, &models.ProxyLog{AppID: 1, Vendor: name, ModelName: name, ResponseCode: 200},
			&models.LLMChatRecord{AppID: 1, Vendor: name, Name: name, PromptTokens: 5, ResponseTokens: 7,
				CacheReadPromptTokens: 2, CacheWritePromptTokens: 3, Cost: 1})
	}
	record(context.Background(), "m-plain")
	record(agent("opencode", authidentity.AgentTypeDetected, call(agentident.ClassSubagent)), "m-builtin")
	record(agent("claude_code", authidentity.AgentTypeToken, nil), "m-token")
	record(agent("made-up-1", authidentity.AgentTypeDeclared, call("made-up-class")), "m-declared")
	record(agent("claude_code", authidentity.AgentTypeDeclared, nil), "m-declared-builtin")
	for i := range 20 { // a registered type is free text: no series of its own
		record(agent(fmt.Sprintf("made-up-registered-%d", i), authidentity.AgentTypeRegistry, nil), "m-registry")
	}
	for _, own := range []models.InteractionType{models.GuardrailJudgeInteraction, models.ContextClassifierInteraction} {
		RecordChatRecord(agent("claude_code", authidentity.AgentTypeDetected, call(agentident.ClassMain)), // the judged request's context
			&models.LLMChatRecord{Vendor: "m-judge", Name: "m-judge", PromptTokens: 5, ResponseTokens: 7, InteractionType: own})
	}
	for _, id := range models.BuiltinAgentTypes {
		record(agent(id, authidentity.AgentTypeToken, nil), "m-all-builtin")
	}

	body := scrapeMetrics(t)
	const metric = "aistudio_agent_tokens_total"
	plain := seriesOf(body, "m-plain")
	if len(plain) == 0 {
		t.Fatal("no series without an agent")
	}
	scope := regexp.MustCompile(`otel_scope_[a-z_]+="[^"]*",?`)
	for model, want := range map[string]string{
		"m-builtin":          `agent_type="opencode",request_class="subagent"`,
		"m-token":            `agent_type="claude_code",request_class="unknown"`,
		"m-declared":         `agent_type="other",request_class="unknown"`,
		"m-declared-builtin": `agent_type="claude_code",request_class="unknown"`,
		"m-registry":         `agent_type="other",request_class="unknown"`,
	} {
		var others, tokens []string
		for _, s := range seriesOf(body, model) {
			if !strings.HasPrefix(s, metric+"{") {
				others = append(others, strings.ReplaceAll(s, model, "m-plain"))
			}
		}
		for _, line := range strings.Split(body, "\n") {
			if strings.HasPrefix(line, metric+"{") && strings.Contains(line, `vendor="`+model+`"`) {
				tokens = append(tokens, scope.ReplaceAllString(line, ""))
			}
		}
		sort.Strings(tokens)
		if !slices.Equal(others, plain) {
			t.Errorf("%s: other metrics' series differ from plain traffic's:\n%s\nwant\n%s", model, strings.Join(others, "\n"), strings.Join(plain, "\n"))
		}
		calls := 1
		if model == "m-registry" {
			calls = 20
		}
		var wantTokens []string
		for tokenType, n := range map[string]int{"cache_read": 2, "cache_write": 3, "completion": 7, "prompt": 5} {
			wantTokens = append(wantTokens, fmt.Sprintf(`%s{%s,type="%s",vendor="%s"} %d`, metric, want, tokenType, model, n*calls))
		}
		sort.Strings(wantTokens)
		if !slices.Equal(tokens, wantTokens) {
			t.Errorf("%s: token series\n%s\nwant\n%s", model, strings.Join(tokens, "\n"), strings.Join(wantTokens, "\n"))
		}
	}
	if got := seriesOf(body, "m-judge"); len(got) == 0 || slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, metric+"{") }) {
		t.Errorf("a guardrail judge's tokens are not its agent's: %s", strings.Join(got, "\n"))
	}

	for _, id := range models.BuiltinAgentTypes {
		if !slices.ContainsFunc(seriesOf(body, "m-all-builtin"), func(s string) bool {
			return strings.HasPrefix(s, metric+"{") && strings.Contains(s, `agent_type="`+id+`"`)
		}) {
			t.Errorf("built-in type %s has no series of its own", id)
		}
	}

	for _, line := range strings.Split(body, "\n") {
		// The malformed header counter has an agent type too, from a fixed list.
		if strings.HasPrefix(line, metric+"{") || strings.HasPrefix(line, "aistudio_agent_headers_invalid_total{") {
			continue
		}
		if strings.Contains(line, "agent_type=") || strings.Contains(line, "request_class=") {
			t.Errorf("agent labels on another metric: %s", line)
		}
	}
	for _, id := range []string{"sessionid", "turnid", "parentid", "subagentid", "made-up", "9.8.7"} {
		if strings.Contains(body, id) {
			t.Errorf("%q is in the metrics", id)
		}
	}
}
