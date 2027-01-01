package proxy

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// downgradeStub is a logOnlyBudgetStub whose budgets can want a cheaper model.
type downgradeStub struct{ logOnlyBudgetStub }

func (*downgradeStub) AnyBudgetDowngrades() bool { return true }

func wants(scope models.BudgetScope, id uint, model string) *budget.Refusal {
	return &budget.Refusal{Budget: string(scope) + " monthly budget", Scope: scope, ScopeID: id, ResetsAt: time.Now().Add(time.Hour),
		BudgetExhaustion: models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: model}, Err: errText("budget exceeded: " + string(scope))}
}

// price sets the prices of a model per output and input token.
func (h *failoverHarness) price(vendor models.Vendor, model string, out, in float64) {
	h.t.Helper()
	require.NoError(h.t, h.db.Create(&models.ModelPrice{ModelName: model, Vendor: string(vendor), CPT: out, CPIT: in, Currency: "USD"}).Error)
}

func newDowngradeHarness(t *testing.T, mutate func(primary, fallback *models.LLM)) (*failoverHarness, *downgradeStub) {
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("fallback"), mutate)
	h.price(models.OPENAI, "gpt-4o", 10, 5)
	h.price(models.OPENAI, "small", 2, 1)
	stub := &downgradeStub{}
	stub.logOnly = []*budget.Refusal{wants(models.BudgetScopeApp, 7, "small")}
	h.proxy.budgetService = stub
	return h, stub
}

func sentModels(v *fakeVendor) (out []string) {
	for _, c := range v.calls() {
		var body struct{ Model string }
		_ = json.Unmarshal(c.Body, &body)
		out = append(out, body.Model)
	}
	return out
}

// On every chat route the vendor gets the cheaper model, the answer names it and
// the switch is recorded.
func TestDowngrade_OnEveryRoute(t *testing.T) {
	t.Parallel()
	for path, body := range map[string]string{
		"/llm/rest/primary/v1/chat/completions":   failoverChatBody,
		"/llm/call/primary/v1/chat/completions":   failoverChatBody,
		"/llm/stream/primary/v1/chat/completions": failoverStreamBody,
		"/ai/primary/v1/chat/completions":         failoverChatBody,
		"/ai/primary/v1/chat/completions?stream":  failoverStreamBody,
	} {
		t.Run(path, func(t *testing.T) {
			h, _ := newDowngradeHarness(t, noFailover)
			resp, answer := h.post(path, body)
			require.Equal(t, http.StatusOK, resp.StatusCode, "%s", answer)
			assert.Equal(t, []string{"small"}, sentModels(h.primaryVendor))
			assert.Equal(t, "primary", resp.Header.Get(hdrServedLLM))
			assert.Equal(t, "small", resp.Header.Get(hdrServedModel))
			assert.Empty(t, resp.Header.Get(hdrFailover))
			if strings.HasPrefix(path, "/ai/") {
				assert.Contains(t, string(answer), `"model":"small"`)
				assert.NotContains(t, string(answer), "gpt-4o")
			}

			h.complianceEvents()
			var ev models.ComplianceEvent
			require.NoError(t, h.db.Where("event_type = ?", budget.DowngradeEvent).Take(&ev).Error)
			assert.JSONEq(t, `{"budget_scope":"app","budget_id":7,"hits":1,"action":"downgrade","from_model":"gpt-4o","to_model":"small","request_id":"`+*ev.RequestID+`"}`, ev.Metadata)
			logs := h.proxyLogs()
			require.Len(t, logs, 1)
			assert.Contains(t, logs[0].RequestBody, `"small"`)
		})
	}
}

// Requests are refused as without a downgrade when the cheaper model cannot serve
// them, and keep their model when it is no dearer.
func TestDowngrade_WhichModelServes(t *testing.T) {
	t.Parallel()
	project := func(model string) *budget.Refusal { return wants(models.BudgetScopeProject, 4, model) }
	for name, c := range map[string]struct {
		model   string // asked for
		allowed []string
		wants   []*budget.Refusal
		served  string // "": refused
	}{
		"not allowed on the LLM":               {model: "gpt-4o", allowed: []string{"^gpt-4o$"}, wants: []*budget.Refusal{project("small")}},
		"without a price":                      {model: "gpt-4o", wants: []*budget.Refusal{project("unpriced")}},
		"own model without a price":            {model: "unpriced", wants: []*budget.Refusal{project("small")}, served: "small"},
		"own model not allowed":                {model: "gpt-4o", allowed: []string{"^small$"}, wants: []*budget.Refusal{project("small")}},
		"own model cheaper":                    {model: "tiny", wants: []*budget.Refusal{project("small")}, served: "tiny"},
		"own model cheaper on input only":      {model: "output-heavy", wants: []*budget.Refusal{project("small")}, served: "small"},
		"own model cheaper on output only":     {model: "input-heavy", wants: []*budget.Refusal{project("small")}, served: "input-heavy"},
		"own model the same on output only":    {model: "same-output", wants: []*budget.Refusal{project("small")}, served: "same-output"},
		"own model without an output price":    {model: "no-output", wants: []*budget.Refusal{project("small")}, served: "small"},
		"own model without an input price":     {model: "no-input", wants: []*budget.Refusal{project("small")}, served: "small"},
		"without an output price":              {model: "gpt-4o", wants: []*budget.Refusal{project("no-output")}},
		"own model at the same price":          {model: "same", wants: []*budget.Refusal{project("small")}, served: "small"},
		"already the cheaper model":            {model: "small", wants: []*budget.Refusal{project("small")}, served: "small"},
		"the cheapest of several":              {model: "gpt-4o", wants: []*budget.Refusal{project("small"), wants(models.BudgetScopeApp, 7, "tiny")}, served: "tiny"},
		"the same price: the first by name":    {model: "gpt-4o", wants: []*budget.Refusal{project("small"), wants(models.BudgetScopeApp, 7, "same")}, served: "same"},
		"one of several cannot serve: refused": {model: "gpt-4o", wants: []*budget.Refusal{project("small"), wants(models.BudgetScopeApp, 7, "unpriced")}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, stub := newDowngradeHarness(t, func(primary, fallback *models.LLM) {
				noFailover(primary, fallback)
				primary.AllowedModels = c.allowed
			})
			h.price(models.OPENAI, "same", 2, 1)
			h.price(models.OPENAI, "tiny", 1, 0.5)
			h.price(models.OPENAI, "output-heavy", 3, 0.5)
			h.price(models.OPENAI, "input-heavy", 1, 9)
			h.price(models.OPENAI, "same-output", 2, 0.5)
			h.price(models.OPENAI, "no-output", 0, 0.5)
			h.price(models.OPENAI, "no-input", 1, 0)
			stub.logOnly = c.wants
			resp, answer := h.post("/llm/rest/primary/v1/chat/completions", strings.Replace(failoverChatBody, "gpt-4o", c.model, 1))
			if c.served == "" {
				assert.Equal(t, http.StatusForbidden, resp.StatusCode, "%s", answer)
				assert.Empty(t, h.primaryVendor.calls())
				assert.Empty(t, resp.Header.Get(hdrServedModel))
				return
			}
			assert.Equal(t, http.StatusOK, resp.StatusCode, "%s", answer)
			assert.Equal(t, []string{c.served}, sentModels(h.primaryVendor))
		})
	}
}

// Only requests that generate text can switch.
func TestDowngrade_OtherRequestsAreRefused(t *testing.T) {
	t.Parallel()
	h, _ := newDowngradeHarness(t, noFailover)
	for _, path := range []string{"/v1/embeddings", "/v1/images/generations", "/v1/moderations"} {
		resp, answer := h.post("/llm/rest/primary"+path, `{"model":"gpt-4o","input":"x","prompt":"x"}`)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, "%s: %s", path, answer)
	}
	assert.Empty(t, h.primaryVendor.calls())
}

// A budget that blocks holds over one that wants a cheaper model.
func TestDowngrade_AnotherBudgetRefuses(t *testing.T) {
	t.Parallel()
	h, stub := newDowngradeHarness(t, noFailover)
	stub.refusal = errText("budget exceeded: LLM monthly budget exceeded")
	resp, answer := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	assert.Contains(t, string(answer), "LLM monthly budget exceeded")
	assert.Empty(t, h.primaryVendor.calls())
}

// The post-auth plugins judge the model that is served, and one that puts the
// dearer model back gets the request refused.
func TestDowngrade_PostAuthPlugins(t *testing.T) {
	t.Parallel()
	h, _ := newDowngradeHarness(t, noFailover)
	var seen string
	putBack := false
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{PostAuth: func(_ http.ResponseWriter, r *http.Request, _ uint) bool {
		body, _ := io.ReadAll(r.Body)
		seen = string(body)
		if putBack {
			body = []byte(failoverChatBody)
			r.ContentLength = int64(len(body))
		}
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		return false
	}})
	resp, answer := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", answer)
	assert.Contains(t, seen, `"small"`)

	putBack = true
	resp, _ = h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	assert.Equal(t, []string{"small"}, sentModels(h.primaryVendor))
}

// After a failover the cheaper model has to fit the LLM that serves.
func TestDowngrade_Failover(t *testing.T) {
	t.Parallel()
	for name, allowed := range map[string][]string{"fits": nil, "does not fit": {"^gpt-4o$"}} {
		t.Run(name, func(t *testing.T) {
			h, _ := newDowngradeHarness(t, func(_, fallback *models.LLM) { fallback.AllowedModels = allowed })
			h.primaryVendor.serveWith(serveStatus(http.StatusServiceUnavailable))
			resp, answer := h.post("/ai/primary/v1/chat/completions", failoverChatBody)
			if allowed != nil {
				assert.NotEqual(t, http.StatusOK, resp.StatusCode, "%s", answer)
				assert.Empty(t, h.fallbackVendor.calls())
				return
			}
			require.Equal(t, http.StatusOK, resp.StatusCode, "%s", answer)
			assert.Equal(t, []string{"small"}, sentModels(h.fallbackVendor))
			assert.Equal(t, "fallback", resp.Header.Get(hdrServedLLM))
			assert.Equal(t, "small", resp.Header.Get(hdrServedModel))
			assert.Equal(t, "true", resp.Header.Get(hdrFailover))
		})
	}
}

// A log-only budget with a downgrade changes nothing and says what it would do.
func TestDowngrade_LogOnly(t *testing.T) {
	t.Parallel()
	h, stub := newDowngradeHarness(t, noFailover)
	stub.logOnly[0].Mode = models.BudgetModeLogOnly
	resp, answer := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", answer)
	assert.Equal(t, []string{"gpt-4o"}, sentModels(h.primaryVendor))
	assert.Empty(t, resp.Header.Get(hdrServedModel))
	h.complianceEvents()
	var ev models.ComplianceEvent
	require.NoError(t, h.db.Where("event_type = ?", budget.LogOnlyEvent).Take(&ev).Error)
	assert.Contains(t, ev.Metadata, `"would_be_action":"downgrade"`)
}

// Where each vendor's requests name their model, and what takes its place.
func TestDowngrade_VendorFormats(t *testing.T) {
	const arn = "arn:aws:bedrock:eu-west-1:123456789012:inference-profile/eu.anthropic.claude-big-v1:0"
	for _, c := range []struct {
		vendor           models.Vendor
		path, body       string
		target           string
		wantPath, wantBy string // the model or path the vendor gets; "": it cannot switch
	}{
		{models.OPENAI, "/v1/chat/completions", `{"model":"big","n":1}`, "small", "/v1/chat/completions", `{"model":"small","n":1}`},
		{models.OPENAI, "/v1/responses", `{"model":"big","input":"<a>"}`, "small", "/v1/responses", `{"input":"<a>","model":"small"}`},
		{models.OPENAI, "/v1/responses/compact", `{"model":"big"}`, "small", "/v1/responses/compact", `{"model":"small"}`},
		{models.OPENAI, "/v1/chat/completions", `{"model":"big","Model":"other"}`, "small", "/v1/chat/completions", `{"model":"small"}`},
		{models.OPENAI, "/v1/batches", `{"model":"big"}`, "small", "", ""},
		{models.ANTHROPIC, "/v1/messages", `{"model":"big"}`, "small", "/v1/messages", `{"model":"small"}`},
		{models.ANTHROPIC, "/v1/messages/count_tokens", `{"model":"big"}`, "small", "/v1/messages/count_tokens", `{"model":"small"}`},
		{models.ANTHROPIC, "/v1/messages/batches", `{"model":"big"}`, "small", "", ""},
		{models.GOOGLEAI, "/v1beta/models/big:generateContent", `{}`, "small", "/v1beta/models/small:generateContent", `{}`},
		{models.GOOGLEAI, "/v1beta/models/big:streamGenerateContent", `{}`, "small", "/v1beta/models/small:streamGenerateContent", `{}`},
		{models.GOOGLEAI, "/v1beta/models/big:embedContent", `{}`, "small", "", ""},
		{models.VERTEX, "/v1/projects/p/locations/l/publishers/google/models/big:generateContent", `{}`, "small", "/v1/projects/p/locations/l/publishers/google/models/small:generateContent", `{}`},
		{models.VERTEX, "/v1/projects/p/locations/l/publishers/anthropic/models/claude-big:streamRawPredict", `{}`, "claude-small", "/v1/projects/p/locations/l/publishers/anthropic/models/claude-small:streamRawPredict", `{}`},
		{models.VERTEX, "/v1/projects/p/locations/l/publishers/anthropic/models/claude-big:rawPredict", `{}`, "gemini-small", "", ""},
		{models.VERTEX, "/v1/projects/p/locations/l/publishers/google/models/big:generateContent", `{}`, "claude-small", "", ""},
		{models.BEDROCK, "/model/amazon.big-v1:0/converse", `{}`, "anthropic.small-v1:0", "/model/anthropic.small-v1:0/converse", `{}`},
		{models.BEDROCK, "/model/" + strings.ReplaceAll(arn, "/", "%2F") + "/converse-stream", `{}`, "amazon.small", "/model/amazon.small/converse-stream", `{}`},
		{models.BEDROCK, "/model/amazon.big/converse", `{}`, arn, "/model/" + strings.ReplaceAll(arn, "/", "%2F") + "/converse", `{}`},
		{models.BEDROCK, "/model/" + strings.ReplaceAll(arn, "/", "%2F") + "/invoke", `{}`, "us.anthropic.small-v1:0", "/model/us.anthropic.small-v1:0/invoke", `{}`},
		{models.BEDROCK, "/model/amazon.big/invoke", `{}`, "anthropic.small-v1:0", "", ""},
		{models.BEDROCK, "/model/amazon.big/invoke-with-response-stream", `{}`, "opaque", "", ""},
		{models.OLLAMA, "/api/chat", `{"model":"big"}`, "small", "/api/chat", `{"model":"small"}`},
		{models.SYSTEMONE, "/v1/chat/completions", `{"model":"big"}`, "small", "", ""},
	} {
		t.Run(string(c.vendor)+" "+c.path+" to "+c.target, func(t *testing.T) {
			p := New(nil, nil, &Config{})
			llm := &models.LLM{Vendor: c.vendor}
			r := httptest.NewRequest(http.MethodPost, "/llm/call/x"+c.path, strings.NewReader(c.body))
			at, own, ok := p.requestModel(r, llm)
			ok = ok && at.set(r, c.target)
			if c.wantPath == "" {
				assert.False(t, ok)
				return
			}
			require.True(t, ok)
			assert.Contains(t, own, "big")
			assert.Equal(t, "/llm/call/x"+c.wantPath, r.URL.EscapedPath())
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			assert.Equal(t, c.wantBy, string(body))
			_, now, ok := p.requestModel(httptest.NewRequest(http.MethodPost, r.URL.EscapedPath(), strings.NewReader(string(body))), llm)
			assert.True(t, ok)
			assert.Equal(t, c.target, now)
		})
	}
}

// A budget that is used up while a request is on its way refuses it no more, but
// a plugin that changes whose request it is gets the budgets asked again.
func TestDowngrade_UsedUpInBetween(t *testing.T) {
	t.Parallel()
	h, stub := newDowngradeHarness(t, noFailover)
	small := stub.logOnly
	var session string
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{PostAuth: func(_ http.ResponseWriter, r *http.Request, _ uint) bool {
		stub.set(func() { stub.logOnly = small })
		if session != "" {
			r.Header.Set("X-Claude-Code-Session-Id", session)
		}
		return false
	}})
	claude := []string{"User-Agent", "claude-cli/2.1.355 (external, cli)", "X-Claude-Code-Session-Id", callSession}
	for _, c := range []struct {
		session string
		status  int
	}{{"", http.StatusOK}, {callTurn, http.StatusForbidden}} {
		session = c.session
		stub.set(func() { stub.logOnly = nil })
		resp, answer := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody, claude...)
		assert.Equal(t, c.status, resp.StatusCode, "%s", answer)
	}
	assert.Equal(t, []string{"gpt-4o"}, sentModels(h.primaryVendor))
}

// A request that the cheaper model refuses as invalid gets the refusal of the
// budget, and the administrator the type and code of the vendor's error.
func TestDowngrade_RefusedByCheaperModel(t *testing.T) {
	t.Parallel()
	const vendorError = `{"error":{"message":"This model's maximum context length is 8 tokens, not 'n'. Got \"my secret plan\"","type":"invalid_request_error","code":"context_length_exceeded"}}`
	refuse := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	for path, body := range map[string]string{
		"/llm/rest/primary/v1/chat/completions":   failoverChatBody,
		"/llm/call/primary/v1/chat/completions":   failoverChatBody,
		"/llm/stream/primary/v1/chat/completions": failoverStreamBody,
		"/ai/primary/v1/chat/completions":         failoverChatBody,
		"/ai/primary/v1/chat/completions?stream":  failoverStreamBody,
	} {
		t.Run(path, func(t *testing.T) {
			h, stub := newDowngradeHarness(t, noFailover)
			later := wants(models.BudgetScopeProject, 4, "small")
			later.ResetsAt = time.Date(2099, 2, 1, 0, 0, 0, 0, time.UTC)
			stub.logOnly = append(stub.logOnly, later)
			h.primaryVendor.serveWith(refuse(http.StatusBadRequest, vendorError))
			resp, answer := h.post(path, body)
			assert.Equal(t, http.StatusForbidden, resp.StatusCode, "%s", answer)
			assert.Contains(t, string(answer), `"budget_exceeded"`)
			assert.Contains(t, string(answer), "project monthly budget")
			assert.Contains(t, string(answer), "cheaper model small, which cannot continue this one. The next budget period starts 2099-02-01 00:00 UTC")
			assert.NotContains(t, string(answer), "context length")
			assert.Empty(t, resp.Header.Get("Retry-After"))
			assert.Empty(t, resp.Header.Get(hdrServedModel))
			assert.Len(t, h.primaryVendor.calls(), 1)

			h.complianceEvents()
			var evs []models.ComplianceEvent
			require.NoError(t, h.db.Where("event_type = ?", budget.DowngradeRefusedEvent).Order("id").Find(&evs).Error)
			require.Len(t, evs, 2, "one for each budget")
			assert.JSONEq(t, `{"budget_scope":"app","budget_id":7,"hits":1,"action":"downgrade","from_model":"gpt-4o","to_model":"small","vendor_status":400,`+
				`"vendor_error_type":"invalid_request_error","vendor_error_code":"context_length_exceeded","request_id":"`+*evs[0].RequestID+`"}`, evs[0].Metadata)
			logs := h.proxyLogs()
			require.Len(t, logs, 1)
			assert.Equal(t, http.StatusForbidden, logs[0].ResponseCode)
		})
	}

	const google = `{"error":{"code":400,"message":"%s","status":"%s","details":[{"reason":"%s"}]}}`
	for name, c := range map[string]struct {
		status int
		body   string
		own    bool // the model was not switched
		want   int
	}{
		"too large":         {status: 413, body: vendorError, want: 403},
		"unprocessable":     {status: 422, body: vendorError, want: 403},
		"no text":           {status: 400, body: "", want: 403},
		"another model":     {status: 400, body: vendorError, own: true, want: 400},
		"key":               {status: 401, body: vendorError, want: 401},
		"not allowed":       {status: 403, body: `{"error":{"message":"no access"}}`, want: 403},
		"no such model":     {status: 404, body: vendorError, want: 404},
		"rate limit":        {status: 429, body: vendorError, want: 429},
		"vendor down":       {status: 503, body: vendorError, want: 503},
		"Google's key":      {status: 400, body: fmt.Sprintf(google, "Not valid.", "INVALID_ARGUMENT", "API_KEY_INVALID"), want: 400},
		"Google's billing":  {status: 400, body: fmt.Sprintf(google, "Not enabled.", "FAILED_PRECONDITION", ""), want: 400},
		"Anthropic's funds": {status: 400, body: `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low"}}`, want: 400},
	} {
		for route, body := range map[string]string{"rest": failoverChatBody, "stream": failoverStreamBody} {
			t.Run(name+" "+route, func(t *testing.T) {
				h, stub := newDowngradeHarness(t, noFailover)
				if c.own {
					stub.logOnly = nil
				}
				h.primaryVendor.serveWith(refuse(c.status, c.body))
				resp, answer := h.post("/llm/"+route+"/primary/v1/chat/completions", body)
				assert.Equal(t, c.want, resp.StatusCode)
				if refused := c.want == 403 && c.status != 403; refused {
					assert.Contains(t, string(answer), "cheaper model small")
				} else {
					assert.Equal(t, c.body, string(answer), "as it came")
					assert.Equal(t, "7", resp.Header.Get("Retry-After"))
				}
			})
		}
	}
}

// The refusal has the vendor's format, and a compressed error is read.
func TestDowngrade_RefusedInVendorFormat(t *testing.T) {
	t.Parallel()
	for path, c := range map[string]struct {
		vendor     models.Vendor
		from, to   string
		body, want string
	}{
		"/v1/messages":                           {models.ANTHROPIC, "claude-big", "claude-small", `{"model":"claude-big","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`, `"type":"permission_error"`},
		"/model/amazon.big-v1:0/converse":        {models.BEDROCK, "amazon.big-v1:0", "amazon.small-v1:0", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`, `"message":"Budget limit exceeded`},
		"/model/amazon.big-v1:0/converse-stream": {models.BEDROCK, "amazon.big-v1:0", "amazon.small-v1:0", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`, `"message":"Budget limit exceeded`},
	} {
		t.Run(path, func(t *testing.T) {
			h, stub := newDowngradeHarness(t, func(p, f *models.LLM) {
				noFailover(p, f)
				p.Vendor, p.DefaultModel = c.vendor, c.from
				if c.vendor == models.BEDROCK {
					p.Metadata = models.JSONMap{"aws_access_key_id": "AKIDTEST", "aws_secret_access_key": "secret", "aws_region": "us-east-1"}
				}
			})
			h.price(c.vendor, c.from, 10, 5)
			h.price(c.vendor, c.to, 2, 1)
			stub.logOnly = []*budget.Refusal{wants(models.BudgetScopeApp, 7, c.to)}
			h.primaryVendor.serveWith(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Encoding", "gzip")
				w.WriteHeader(http.StatusBadRequest)
				z := gzip.NewWriter(w)
				_, _ = z.Write([]byte(`{"message":"too long","error":{"type":"invalid_request_error","message":"too long"}}`))
				_ = z.Close()
			})
			resp, answer := h.post("/llm/call/primary"+path, c.body)
			assert.Equal(t, http.StatusForbidden, resp.StatusCode)
			assert.Contains(t, string(answer), c.want)
			assert.Contains(t, string(answer), "the cheaper model "+c.to)
			h.complianceEvents()
			var ev models.ComplianceEvent
			require.NoError(t, h.db.Where("event_type = ?", budget.DowngradeRefusedEvent).Take(&ev).Error)
			assert.Contains(t, ev.Metadata, `"vendor_error_type":"invalid_request_error"`)
			assert.NotContains(t, ev.Metadata, "too long")
		})
	}
}

// Only the type and code of a vendor's error are kept, and only if they look like it.
func TestReadVendorError(t *testing.T) {
	long := strings.Repeat("a", 1000)
	for body, want := range map[string][2]string{
		`{"error":{"message":"my secret plan","type":"invalid_request_error","code":"context_length_exceeded"}}`: {"invalid_request_error", "context_length_exceeded"},
		`{"type":"error","error":{"type":"invalid_request_error","message":"my secret plan"}}`:                   {"invalid_request_error", ""},
		`[{"error":{"message":"my secret plan","status":"INVALID_ARGUMENT","code":400}}]`:                        {"INVALID_ARGUMENT", "400"},
		`{"error":{"type":"my secret plan","code":"/home/ann/secret"}}`:                                          {"", ""},
		`{"error":{"type":"a\nb","code":{"my":"plan"}}}`:                                                         {"", ""},
		`{"error":{"type":"` + long + `","code":null}}`:                                                          {long[:maxVendorCode], ""},
		`{"error":"my secret plan"}`:                                                                             {"", ""},
		`{"message":"my secret plan"}`:                                                                           {"", ""},
		`<html>`:                                                                                                 {"", ""},
	} {
		kind, code, invalid := readVendorError(http.Header{}, []byte(body))
		assert.Equal(t, want, [2]string{kind, code}, body)
		assert.True(t, invalid)
	}
	aws := http.Header{}
	aws.Set("X-Amzn-ErrorType", "ValidationException:http://internal.amazon.com/coral/")
	kind, _, _ := readVendorError(aws, []byte(`{"message":"my secret plan"}`))
	assert.Equal(t, "ValidationException", kind)
}

// Nothing of the caller's text that a vendor repeats is stored.
func TestDowngrade_VendorMessageIsNotStored(t *testing.T) {
	t.Parallel()
	h, _ := newDowngradeHarness(t, noFailover)
	for _, message := range []string{`Malformed input: {\"my secret plan\": 1}`, `Invalid value: 'hunter2-password'`, `Invalid path /home/ann/secret/file.go`} {
		h.primaryVendor.serveWith(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"` + message + `","type":"invalid_request_error"}}`))
		})
		resp, _ := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
		require.Equal(t, http.StatusForbidden, resp.StatusCode)
	}
	h.proxy.logOnlyBudgets.flush()
	h.complianceEvents()
	var evs []models.ComplianceEvent
	require.NoError(t, h.db.Find(&evs).Error)
	require.NotEmpty(t, evs)
	for _, ev := range evs {
		for _, secret := range []string{"secret", "hunter2", "Invalid", "Malformed"} {
			assert.NotContains(t, ev.Metadata+ev.Description, secret)
		}
	}
}

// The client chooses the model's name: however many it makes up, they leave one
// event and one timer per budget and no price.
func TestDowngrade_MadeUpModelNames(t *testing.T) {
	t.Parallel()
	h, _ := newDowngradeHarness(t, noFailover)
	prices := func() (n int64) {
		require.NoError(t, h.db.Unscoped().Model(&models.ModelPrice{}).Count(&n).Error)
		return n
	}
	before := prices()
	const requests = 20
	for i := range requests {
		name := fmt.Sprintf("made-up-%d", i)
		if i%2 == 0 {
			name += strings.Repeat("é", 50_000)
		}
		resp, answer := h.post("/llm/rest/primary/v1/chat/completions", strings.Replace(failoverChatBody, "gpt-4o", name, 1))
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s", answer)
	}
	h.proxy.waitForAnalyzers()
	h.proxy.logOnlyBudgets.mu.Lock()
	assert.Len(t, h.proxy.logOnlyBudgets.budgets, 1)
	h.proxy.logOnlyBudgets.mu.Unlock()
	h.proxy.logOnlyBudgets.flush()
	h.complianceEvents()
	var evs []models.ComplianceEvent
	require.NoError(t, h.db.Where("event_type = ?", budget.DowngradeEvent).Order("id").Find(&evs).Error)
	require.Len(t, evs, 2, "the first one at once, the others together")
	assert.Contains(t, evs[1].Metadata, fmt.Sprintf(`"hits":%d`, requests-1))
	for _, ev := range evs {
		assert.Less(t, len(ev.Metadata), 500)
	}
	assert.Equal(t, before, prices())
}

// skipStub notes which checks of the session cap count in the metrics.
type skipStub struct {
	downgradeStub
	counts []bool
}

func (s *skipStub) CheckSessionCap(ctx context.Context, _ budget.Session) ([]*budget.Refusal, error) {
	s.set(func() { s.counts = append(s.counts, budget.Counts(ctx)) })
	return nil, nil
}

// The budgets are asked twice for a request, which counts once.
func TestDowngrade_CountsOnce(t *testing.T) {
	t.Parallel()
	h, _ := newDowngradeHarness(t, noFailover)
	stub := &skipStub{}
	stub.logOnly = []*budget.Refusal{wants(models.BudgetScopeApp, 7, "small")}
	h.proxy.budgetService = stub
	resp, answer := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", answer)
	assert.Equal(t, []bool{false, true}, stub.counts)
}

// The usage record has the model that answered and its price, wherever a vendor's
// requests name the model, and also when the answer is streamed.
func TestDowngrade_RecordedModelAndCost(t *testing.T) {
	t.Parallel()
	const (
		openAI    = `{"id":"c","object":"chat.completion","created":1,"model":"small","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":6,"completion_tokens":5,"total_tokens":11}}`
		openAISSE = `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"small","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}` + "\n\n" +
			`data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"small","choices":[],"usage":{"prompt_tokens":6,"completion_tokens":5,"total_tokens":11}}` + "\n\ndata: [DONE]\n\n"
		anthropicSSE = "event: message_start\n" + `data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"small","content":[],"usage":{"input_tokens":6,"output_tokens":1}}}` + "\n\n" +
			"event: content_block_start\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
			"event: content_block_delta\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}` + "\n\n" +
			"event: content_block_stop\n" + `data: {"type":"content_block_stop","index":0}` + "\n\n" +
			"event: message_delta\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}` + "\n\n" +
			"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
		gemini   = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":6,"candidatesTokenCount":5,"totalTokenCount":11},"modelVersion":"small"}`
		converse = `{"output":{"message":{"role":"assistant","content":[{"text":"hi"}]}},"stopReason":"end_turn","usage":{"inputTokens":6,"outputTokens":5,"totalTokens":11}}`
		messages = `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`
		contents = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	)
	for name, c := range map[string]struct {
		vendor             models.Vendor
		path, body, answer string
		sse                bool
		sent               string // the vendor's path
	}{
		"OpenAI":              {vendor: models.OPENAI, path: "/llm/rest/primary/v1/chat/completions", body: `{"model":"big","messages":[{"role":"user","content":"hi"}]}`, answer: openAI},
		"OpenAI, streamed":    {vendor: models.OPENAI, path: "/llm/stream/primary/v1/chat/completions", body: `{"model":"big","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`, answer: openAISSE, sse: true},
		"Anthropic, streamed": {vendor: models.ANTHROPIC, path: "/llm/call/primary/v1/messages", body: `{"model":"big","max_tokens":9,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, answer: anthropicSSE, sse: true},
		"Gemini":              {vendor: models.GOOGLEAI, path: "/llm/call/primary/v1beta/models/big:generateContent", body: contents, answer: gemini, sent: "/models/small:generateContent"},
		"Gemini, streamed":    {vendor: models.GOOGLEAI, path: "/llm/call/primary/v1beta/models/big:streamGenerateContent?alt=sse", body: contents, answer: "data: " + gemini + "\n\n", sse: true, sent: "/models/small:streamGenerateContent"},
		"Bedrock":             {vendor: models.BEDROCK, path: "/llm/call/primary/model/big/converse", body: messages, answer: converse, sent: "/model/small/converse"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, stub := newDowngradeHarness(t, func(p, f *models.LLM) {
				noFailover(p, f)
				p.Vendor, p.DefaultModel = c.vendor, "big"
				if c.vendor == models.BEDROCK {
					p.Metadata = models.JSONMap{"aws_access_key_id": "AKIDTEST", "aws_secret_access_key": "secret", "aws_region": "us-east-1"}
				}
			})
			h.price(c.vendor, "big", 10, 5)
			if c.vendor != models.OPENAI {
				h.price(c.vendor, "small", 2, 1)
			}
			stub.logOnly = []*budget.Refusal{wants(models.BudgetScopeApp, 7, "small")}
			sent := make(chan string, 4)
			h.primaryVendor.serveWith(func(w http.ResponseWriter, r *http.Request) {
				sent <- r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				if c.sse {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				_, _ = w.Write([]byte(c.answer))
			})
			resp, answer := h.post(c.path, c.body)
			require.Equal(t, http.StatusOK, resp.StatusCode, "%s", answer)
			assert.Equal(t, "small", resp.Header.Get(hdrServedModel))
			assert.Contains(t, <-sent, c.sent)
			rec := waitForChatRecord(t, h)
			assert.Equal(t, "small", rec.Name)
			assert.Equal(t, 6, rec.PromptTokens)
			assert.Equal(t, 5, rec.ResponseTokens)
			assert.InDelta(t, (6*1+5*2)*10000, rec.Cost, 1e-6, "at the cheaper model's price")
		})
	}
}

// capStub wants a cheaper model for the session caps in it.
type capStub struct {
	downgradeStub
	caps []budget.SessionCapData
}

func (s *capStub) CheckSessionCap(context.Context, budget.Session) (passed []*budget.Refusal, _ error) {
	s.set(func() {
		for _, c := range s.caps {
			passed = append(passed, &budget.Refusal{Budget: "session spend cap", SessionCap: c.Name(),
				BudgetExhaustion: models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: "small"}, Err: errText("budget exceeded: session spend cap exceeded")})
		}
	})
	return passed, nil
}

// A session cap switches the model too. Its event names the cap, and the switches of
// one cap don't hide those of another.
func TestDowngrade_SessionCaps(t *testing.T) {
	t.Parallel()
	h, _ := newDowngradeHarness(t, noFailover)
	stub := &capStub{}
	h.proxy.budgetService = stub
	project := func(id, class string) budget.SessionCapData {
		return budget.SessionCapData{Scope: models.SessionCapProject, ScopeID: id, AutonomyClass: class}
	}
	for _, caps := range [][]budget.SessionCapData{
		{project("7", "")}, {project("7", "")}, {project("7", "")},
		{project("8", "")},
		{project("7", "autonomous"), {Scope: models.SessionCapAgentType, ScopeID: "codex"}},
	} {
		stub.set(func() { stub.caps = caps })
		resp, answer := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s", answer)
	}
	assert.Equal(t, []string{"small", "small", "small", "small", "small"}, sentModels(h.primaryVendor))

	h.proxy.waitForAnalyzers()
	h.proxy.logOnlyBudgets.flush()
	h.complianceEvents()
	var evs []models.ComplianceEvent
	require.NoError(t, h.db.Where("event_type = ?", budget.DowngradeEvent).Order("id").Find(&evs).Error)
	hits := map[string][]int64{}
	for _, ev := range evs {
		var meta budgetDowngradeMetadata
		require.NoError(t, json.Unmarshal([]byte(ev.Metadata), &meta))
		hits[meta.SessionCap] = append(hits[meta.SessionCap], meta.Hits)
	}
	assert.Equal(t, map[string][]int64{"project:7": {1, 2}, "project:8": {1}, "project:7:autonomous": {1}, "agent_type:codex": {1}}, hits)
}

// countedBody counts what is read of it.
type countedBody struct {
	io.Reader
	read int
}

func (b *countedBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.read += n
	return n, err
}

// A native operation limits its own body. Looking for the model reads no more than
// that, whether or not a budget is used up.
func TestDowngrade_LimitsNativeBodies(t *testing.T) {
	t.Parallel()
	const limit = 4096
	h, stub := newDowngradeHarness(t, func(p, f *models.LLM) {
		noFailover(p, f)
		p.Vendor, p.DefaultModel = models.ANTHROPIC, "big"
	})
	h.price(models.ANTHROPIC, "big", 10, 5)
	h.price(models.ANTHROPIC, "small", 2, 1)
	h.proxy.config.NativeMaxBodyBytes = limit
	handler := h.proxy.Handler()
	post := func(size int) (*httptest.ResponseRecorder, int) {
		const head, tail = `{"model":"big","messages":[{"role":"user","content":"`, `"}]}`
		body := &countedBody{Reader: strings.NewReader(head + strings.Repeat("a", size-len(head)-len(tail)) + tail)}
		r := httptest.NewRequest(http.MethodPost, "/llm/rest/primary/v1/messages/count_tokens", body)
		r.ContentLength = -1 // chunked
		r.Header.Set("Authorization", "Bearer "+h.apiKey)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w, body.read
	}

	w, read := post(1 << 20)
	assert.Equal(t, http.StatusForbidden, w.Code, "%s", w.Body)
	assert.LessOrEqual(t, read, limit+1, "one more byte tells that it is too long")
	stub.set(func() { stub.logOnly = nil })
	w, read = post(1 << 20)
	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code, "%s", w.Body)
	assert.LessOrEqual(t, read, limit+1)
	assert.Empty(t, h.primaryVendor.calls())

	w, _ = post(limit)
	assert.Equal(t, http.StatusOK, w.Code, "%s", w.Body)
	stub.set(func() { stub.logOnly = []*budget.Refusal{wants(models.BudgetScopeApp, 7, "small")} })
	w, _ = post(limit - 2) // the name of the cheaper model is two letters longer
	assert.Equal(t, http.StatusOK, w.Code, "%s", w.Body)
	assert.Equal(t, []string{"big", "small"}, sentModels(h.primaryVendor))
}

// A model in the URL can't lead to another endpoint.
func TestDowngrade_ModelStaysInItsPathSegment(t *testing.T) {
	const path = "/llm/call/primary/model/amazon.big-v1:0/converse"
	for model, want := range map[string]string{
		".": "", "..": "", "a/../b": "", "a/./b": "", "../x": "", "a/..": "",
		"amazon.small..v1": "/llm/call/primary/model/amazon.small..v1/converse",
		"arn:aws:bedrock:us-east-1:1:inference-profile/us.amazon.small-v1:0": "/llm/call/primary/model/arn:aws:bedrock:us-east-1:1:inference-profile/us.amazon.small-v1:0/converse",
	} {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		assert.Equal(t, want != "", modelInBedrock.set(r, model), model)
		if want == "" {
			want = path
		}
		assert.Equal(t, want, r.URL.Path, model)
	}
}
