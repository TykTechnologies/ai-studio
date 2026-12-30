package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// spentBudget is the refusal of a used-up App budget. Its text has no name of
// the budget, as an edge's own check of an App (budget_service.go) has it.
func spentBudget() error {
	return &budget.Refusal{
		Budget: "app weekly budget", Scope: models.BudgetScopeApp, ScopeID: 7,
		ResetsAt: time.Date(2027, 1, 4, 1, 0, 0, 0, time.FixedZone("", 3600)),
		Err:      errors.New("budget exceeded: current=5, estimated=0, limit=5"),
	}
}

const spentBudgetReason = "Budget limit exceeded: app weekly budget: current=5, estimated=0, limit=5. The next budget period starts 2027-01-04 00:00 UTC"

// budgetRoute is a request in the format of a vendor's own API.
type budgetRoute struct {
	name   string
	vendor models.Vendor
	paths  []string
	body   string
}

var budgetRoutes = []budgetRoute{
	{"openai chat", models.OPENAI, []string{"/llm/rest/primary/v1/chat/completions", "/llm/stream/primary/v1/chat/completions", "/llm/call/primary/v1/chat/completions"},
		`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]%s}`},
	{"openai responses", models.OPENAI, []string{"/llm/rest/primary/v1/responses", "/llm/stream/primary/v1/responses", "/llm/call/primary/v1/responses"},
		`{"model":"gpt-4o","input":"hi"%s}`},
	{"ollama", models.OLLAMA, []string{"/llm/rest/primary/v1/chat/completions", "/llm/stream/primary/v1/chat/completions"},
		`{"model":"llama3","messages":[{"role":"user","content":"hi"}]%s}`},
	{"anthropic", models.ANTHROPIC, []string{"/llm/rest/primary/v1/messages", "/llm/stream/primary/v1/messages", "/llm/call/primary/v1/messages"},
		`{"model":"claude-sonnet-4-5","max_tokens":9,"messages":[{"role":"user","content":"hi"}]%s}`},
	{"anthropic native", models.ANTHROPIC, []string{"/llm/rest/primary/v1/messages/count_tokens"},
		`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]%s}`},
	{"google", models.GOOGLEAI, []string{"/llm/rest/primary/v1beta/models/gemini-2.5-pro:generateContent", "/llm/stream/primary/v1beta/models/gemini-2.5-pro:streamGenerateContent"},
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]%s}`},
	{"vertex", models.VERTEX, []string{"/llm/rest/primary/v1/projects/p/locations/l/publishers/google/models/gemini-2.5-pro:generateContent", "/llm/stream/primary/v1/projects/p/locations/l/publishers/google/models/gemini-2.5-pro:streamGenerateContent"},
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]%s}`},
	{"bedrock", models.BEDROCK, []string{"/llm/rest/primary/model/anthropic.claude-3/converse", "/llm/stream/primary/model/anthropic.claude-3/converse-stream"},
		`{"messages":[{"role":"user","content":[{"text":"hi"}]}]%s}`},
}

// refusals posts every route's request, streaming and not, with the budget
// check answering err, and gives check the answer.
func refusals(t *testing.T, err error, check func(t *testing.T, vendor models.Vendor, resp *http.Response, body []byte)) {
	for _, rt := range budgetRoutes {
		h := newFailoverHarness(t, serveOpenAIText("never"), serveOpenAIText("never"), asVendor(rt.vendor))
		h.proxy.budgetService = denyBudget{err: err}
		for _, path := range rt.paths {
			for _, stream := range []string{"", `,"stream":true`} {
				if stream != "" && (rt.name == "anthropic native" || rt.vendor == models.GOOGLEAI || rt.vendor == models.VERTEX || rt.vendor == models.BEDROCK) {
					continue // the path says whether these stream
				}
				t.Run(rt.name+" "+path+stream, func(t *testing.T) {
					post := h.post
					if rt.vendor == models.BEDROCK {
						post = func(path, body string, _ ...string) (*http.Response, []byte) { return h.postBedrock(path, body) }
					}
					resp, got := post(path, fmt.Sprintf(rt.body, stream))
					assert.Equal(t, "application/json", resp.Header.Get("Content-Type"))
					assert.Empty(t, resp.Header.Get("Retry-After"), "Codex would wait for that long")
					assert.NotContains(t, string(got), "prompt is too long", "Claude Code would compact and retry")
					check(t, rt.vendor, resp, got)
				})
			}
		}
		assert.Empty(t, h.primaryVendor.calls(), "a refused request never reaches the vendor")
	}
}

// On the /llm/ routes a spent budget is refused in the error format of the
// vendor's API, with the budget and the start of its next period, so an SDK
// or a coding agent shows the reason.
func TestBudgetRefusal_VendorFormat(t *testing.T) {
	t.Parallel()
	openAI := `{"status":403,"message":"Budget limit exceeded","error":{"message":"` + spentBudgetReason + `","type":"permission_error","code":"budget_exceeded"}}`
	google := `{"status":403,"message":"Budget limit exceeded","error":{"code":403,"message":"` + spentBudgetReason + `","status":"PERMISSION_DENIED"}}`
	want := map[models.Vendor]string{
		models.OPENAI: openAI,
		models.OLLAMA: openAI,
		// No top-level message: Claude Code would show only that.
		models.ANTHROPIC: `{"type":"error","status":403,"error":{"type":"permission_error","message":"` + spentBudgetReason + `"}}`,
		models.GOOGLEAI:  google,
		models.VERTEX:    google,
		models.BEDROCK:   `{"status":403,"message":"` + spentBudgetReason + `","error":"budget exceeded: current=5, estimated=0, limit=5"}`,
	}
	refusals(t, spentBudget(), func(t *testing.T, vendor models.Vendor, resp *http.Response, body []byte) {
		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		assert.JSONEq(t, want[vendor], string(body))
		if vendor == models.BEDROCK {
			assert.Equal(t, "AccessDeniedException", resp.Header.Get("X-Amzn-ErrorType"))
		}
	})
}

// A check that could not run is a 503 that says so in the same formats,
// without the database error behind it.
func TestBudgetRefusal_CheckUnavailableVendorFormat(t *testing.T) {
	t.Parallel()
	const reason = "Budget check unavailable, retry shortly"
	openAI := `{"status":503,"message":"` + reason + `","error":{"message":"` + reason + `","type":"api_error","code":"budget_check_unavailable"}}`
	google := `{"status":503,"message":"` + reason + `","error":{"code":503,"message":"` + reason + `","status":"UNAVAILABLE"}}`
	want := map[models.Vendor]string{
		models.OPENAI:    openAI,
		models.OLLAMA:    openAI,
		models.ANTHROPIC: `{"type":"error","status":503,"error":{"type":"api_error","message":"` + reason + `"}}`,
		models.GOOGLEAI:  google,
		models.VERTEX:    google,
		models.BEDROCK:   `{"status":503,"message":"` + reason + `"}`,
	}
	err := fmt.Errorf("%w: reading app 3: disk I/O error", services.ErrBudgetCheckUnavailable)
	refusals(t, err, func(t *testing.T, vendor models.Vendor, resp *http.Response, body []byte) {
		assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
		assert.JSONEq(t, want[vendor], string(body))
		if vendor == models.BEDROCK {
			assert.Equal(t, "ServiceUnavailableException", resp.Header.Get("X-Amzn-ErrorType"))
		}
	})
}

// The bridges say which budget and when its next period starts too, in the
// format they already used.
func TestBudgetRefusal_BridgesSayWhichBudgetAndWhen(t *testing.T) {
	t.Parallel()
	for _, vendor := range []models.Vendor{models.OPENAI, models.ANTHROPIC, models.GOOGLEAI, models.BEDROCK} {
		h := newFailoverHarness(t, serveOpenAIText("never"), serveOpenAIText("never"), asVendor(vendor))
		h.proxy.budgetService = denyBudget{err: spentBudget()}
		for _, b := range bedrockBridges {
			if b.anthropic && vendor != models.BEDROCK {
				continue // the Messages bridge translates to Bedrock only
			}
			t.Run(string(vendor)+" "+b.name, func(t *testing.T) {
				resp, body := b.post(h)
				require.Equal(t, http.StatusForbidden, resp.StatusCode, "body: %s", body)
				assert.Empty(t, resp.Header.Get("Retry-After"))
				var got struct {
					Error struct{ Message, Type string }
				}
				require.NoError(t, json.Unmarshal(body, &got), "body: %s", body)
				assert.Equal(t, spentBudgetReason, got.Error.Message)
				assert.Equal(t, "permission_error", got.Error.Type)
			})
		}
	}
}

// On the Anthropic Messages bridge a check that could not run is an api_error,
// as on /llm/, so that Claude Code shows the reason. A vendor's own 503 stays
// an overloaded_error.
func TestBudgetRefusal_CheckUnavailableOnTheMessagesBridge(t *testing.T) {
	t.Parallel()
	for _, b := range bedrockBridges {
		if !b.anthropic {
			continue
		}
		t.Run(b.name, func(t *testing.T) {
			h, v := converseHarness(t, false)
			v.fail(http.StatusServiceUnavailable, `{"message":"too busy"}`)
			errorType := func() (string, string) {
				resp, body := b.post(h)
				require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "body: %s", body)
				var got struct {
					Error struct{ Message, Type string }
				}
				require.NoError(t, json.Unmarshal(body, &got), "body: %s", body)
				return got.Error.Type, got.Error.Message
			}
			typ, _ := errorType()
			assert.Equal(t, "overloaded_error", typ, "the vendor's own overload")

			h.proxy.budgetService = denyBudget{err: fmt.Errorf("%w: disk I/O error", services.ErrBudgetCheckUnavailable)}
			typ, msg := errorType()
			assert.Equal(t, "api_error", typ)
			assert.Equal(t, "Budget check unavailable, retry shortly", msg)
		})
	}
}

func TestBudgetRefusalReason(t *testing.T) {
	resets := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	refusal := func(name, text string, at time.Time) error {
		return &budget.Refusal{Budget: name, ResetsAt: at, Err: errors.New(text)}
	}
	for name, c := range map[string]struct {
		status int
		err    error
		want   string
	}{
		"text names the budget": {403, refusal("team monthly budget", "team monthly budget exceeded", resets),
			"Budget limit exceeded: team monthly budget exceeded. The next budget period starts 2027-02-01 00:00 UTC"},
		"name in another case": {403, refusal("App monthly budget", "app monthly budget exceeded (budget is 0)", resets),
			"Budget limit exceeded: app monthly budget exceeded (budget is 0). The next budget period starts 2027-02-01 00:00 UTC"},
		"no reset time":   {403, refusal("LLM daily budget", "LLM daily budget exceeded", time.Time{}), "Budget limit exceeded: LLM daily budget exceeded"},
		"wrapped refusal": {403, fmt.Errorf("budget exceeded: %w", refusal("user daily budget", "user daily budget exceeded", resets)), "Budget limit exceeded: user daily budget exceeded. The next budget period starts 2027-02-01 00:00 UTC"},
		"no details":      {403, errors.New("budget exceeded: spend in several currencies"), "Budget limit exceeded: spend in several currencies"},
		"inactive App":    {403, fmt.Errorf("app 3: %w", services.ErrAppInactive), services.AppInactiveMessage},
		"check failed":    {503, fmt.Errorf("%w: disk I/O error", services.ErrBudgetCheckUnavailable), "Budget check unavailable, retry shortly"},
	} {
		t.Run(name, func(t *testing.T) {
			status, msg := budgetDenial(c.err, "Budget limit exceeded")
			assert.Equal(t, c.status, status)
			assert.Equal(t, c.want, budgetRefusalReason(status, msg, c.err))
		})
	}
}
