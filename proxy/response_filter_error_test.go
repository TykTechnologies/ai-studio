package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/scripting/engine"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// fakeScripts runs filter scripts by name for the test: "fails" returns an
// error, "panics" panics, "blocks" blocks, any other passes. The engine is
// process-global, so a test that uses it must not be parallel.
func fakeScripts(t *testing.T) {
	prev := engine.Registered()
	t.Cleanup(func() { engine.Register(prev) })
	engine.Register(func(script []byte, in *engine.ScriptInput, _ services.ServiceInterface) (*engine.ScriptOutput, error) {
		switch string(script) {
		case "fails":
			return nil, errors.New("script timed out")
		case "panics":
			panic("divide by zero")
		case "blocks":
			return &engine.ScriptOutput{Block: true, Message: "blocked by script"}, nil
		}
		return &engine.ScriptOutput{Payload: in.RawInput}, nil
	})
}

func responseScript(script string) *models.Filter {
	return &models.Filter{Name: "script " + script, Kind: models.FilterKindScript, Script: []byte(script), ResponseFilter: true}
}

// helloFlagger flags the text of cutOffVendors' answers.
type helloFlagger struct{}

func (helloFlagger) Capabilities() guardrails.Capabilities { return guardrails.Capabilities{} }

func (helloFlagger) Classify(_ context.Context, in guardrails.Input) (guardrails.Verdict, error) {
	v := guardrails.Verdict{}
	for _, s := range in.Segments {
		if strings.Contains(s.Text, "hello") {
			v.Flagged = true
			v.Findings = append(v.Findings, guardrails.Finding{Detector: "forbidden", Score: 1, SegmentIndex: s.Index})
		}
	}
	return v, nil
}

var registerHello sync.Once

func helloResponseGuardrail() *models.Filter {
	registerHello.Do(func() {
		guardrails.RegisterSpec(guardrails.Spec{Name: "test_hello", DisplayName: "hello", OpenDetectors: true})
		guardrails.RegisterFactory("test_hello", func(guardrails.Config) (guardrails.Provider, error) { return helloFlagger{}, nil })
	})
	f := forbiddenResponseGuardrail()
	f.Name, f.Config["provider"] = "hello", "test_hello"
	return f
}

// buffered is the route for an answer that is not streamed.
func (e endRoute) buffered() endRoute {
	e.body = strings.Replace(e.body, `"stream":true,`, "", 1)
	e.path = strings.Replace(strings.Replace(e.path, "/llm/stream/", "/llm/rest/", 1), "/converse-stream", "/converse", 1)
	return e
}

// A response guardrail runs although a script filter listed before it failed,
// on every route. The script filter alone still lets the answer through.
func TestResponseFilterError_GuardrailAfterItStillBlocks(t *testing.T) {
	fakeScripts(t)
	for _, route := range endRoutes() {
		for name, route := range map[string]endRoute{"streamed": route, "buffered": route.buffered()} {
			for _, guarded := range []bool{true, false} {
				t.Run(route.name+"/"+name+map[bool]string{true: "/guardrail", false: "/script only"}[guarded], func(t *testing.T) {
					h := route.harness(t, func(v cutOffVendor) http.HandlerFunc {
						streamed := v.serve(true, func(w http.ResponseWriter, _ *http.Request) { v.stops(t, w) })
						return func(w http.ResponseWriter, r *http.Request) {
							body, _ := io.ReadAll(r.Body)
							if strings.HasSuffix(r.URL.Path, "-stream") || strings.Contains(string(body), `"stream":true`) {
								streamed(w, r)
								return
							}
							w.Header().Set("Content-Type", "application/json")
							if v.vendor == models.BEDROCK {
								_, _ = io.WriteString(w, `{"output":{"message":{"role":"assistant","content":[{"text":"hello"}]}},"stopReason":"end_turn","usage":{"inputTokens":7,"outputTokens":5,"totalTokens":12}}`)
								return
							}
							_, _ = io.WriteString(w, `{"id":"c","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":5,"total_tokens":12}}`)
						}
					})
					h.primary.Filters = []*models.Filter{responseScript("fails")}
					if guarded {
						h.primary.Filters = append(h.primary.Filters, helloResponseGuardrail())
					}
					require.NoError(t, h.db.Save(h.primary).Error)
					require.NoError(t, h.proxy.loadResources())

					resp, got, err := route.post(h)
					require.NoError(t, err)
					if name == "buffered" {
						require.Equal(t, "application/json", resp.Header.Get("Content-Type"), "the answer was streamed")
					} else if !guarded {
						require.Contains(t, resp.Header.Get("Content-Type"), "stream", "the answer was not streamed")
					}
					if !guarded {
						assert.Contains(t, got, "hello")
						assert.Equal(t, http.StatusOK, waitForLogs(t, h, 1)[0].ResponseCode)
						return
					}
					assert.NotContains(t, got, "hello")
					assert.Contains(t, got, "Response blocked by policy")
					if name == "buffered" || route.vendor != models.BEDROCK { // a blocked Bedrock stream is not logged
						assert.Equal(t, http.StatusBadRequest, waitForLogs(t, h, 1)[0].ResponseCode)
					}
				})
			}
		}
	}
}

// Every filter after a failed one runs, and the error is reported only if none
// of them blocks.
func TestResponseFilterError_Chain(t *testing.T) {
	fakeScripts(t)
	for name, tc := range map[string]struct {
		filters []*models.Filter
		blocked bool
		err     string // the filter it names
	}{
		"script blocks after an error":    {[]*models.Filter{responseScript("fails"), responseScript("blocks")}, true, ""},
		"script blocks after a panic":     {[]*models.Filter{responseScript("panics"), responseScript("blocks")}, true, ""},
		"guardrail blocks after two":      {[]*models.Filter{responseScript("fails"), responseScript("panics"), helloResponseGuardrail()}, true, ""},
		"guardrail blocks before it":      {[]*models.Filter{helloResponseGuardrail(), responseScript("fails")}, true, ""},
		"nothing blocks":                  {[]*models.Filter{responseScript("fails"), responseScript("passes")}, false, "script fails"},
		"the first of two errors":         {[]*models.Filter{responseScript("fails"), responseScript("panics")}, false, "script fails"},
		"a clean text passes a guardrail": {[]*models.Filter{responseScript("panics"), forbiddenResponseGuardrail()}, false, "script panics"},
	} {
		t.Run(name, func(t *testing.T) {
			llm := &models.LLM{Vendor: models.OPENAI, Filters: tc.filters}
			r := httptest.NewRequest(http.MethodPost, "/", nil)
			for way, run := range map[string]func() (bool, string, error){
				"buffered": func() (bool, string, error) {
					return ExecuteBufferedResponseFilters(llm, nil, BufferedResponse{Body: []byte(`{"choices":[{"message":{"content":"hello"}}]}`)}, 200, r)
				},
				"chunk": func() (bool, string, error) {
					return ExecuteStreamTextFilters(llm, nil, "hello", nil, 200, 0, "hello", withStreamChecks(r))
				},
				"final": func() (bool, string, error) {
					return ExecuteFinalResponseFilters(llm, nil, 200, 1, "hello", nil, withStreamChecks(r))
				},
			} {
				blocked, msg, err := run()
				assert.Equal(t, tc.blocked, blocked, way)
				assert.Equal(t, tc.blocked, msg != "", way)
				if tc.err == "" {
					assert.NoError(t, err, way)
				} else {
					assert.ErrorContains(t, err, tc.err, way)
				}
			}
		})
	}
}
