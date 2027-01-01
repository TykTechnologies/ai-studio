package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// Guardrails read the message roles of OpenAI's Chat Completions and
// Responses APIs the same way.

// roleAPIs are the two APIs: the filter format, the path and the key of the
// message list.
var roleAPIs = []struct{ name, format, path, list string }{
	{"chat completions", "openai", "/v1/chat/completions", "messages"},
	{"responses", requestFilterFormatOpenAIResponses, "/v1/responses", "input"},
}

type roleMsg struct {
	role    string
	content any
}

func roleBody(t testing.TB, list string, msgs ...roleMsg) []byte {
	t.Helper()
	items := make([]map[string]any, len(msgs))
	for i, m := range msgs {
		items[i] = map[string]any{"role": m.role, "content": m.content}
	}
	b, err := json.Marshal(map[string]any{"model": "gpt-4o", list: items})
	require.NoError(t, err)
	return b
}

const roleRecorderProvider = "proxy_test_role_recorder"

// roleRecorder records the segments it is sent and flags nothing.
type roleRecorder struct {
	mu   sync.Mutex
	segs []guardrails.Segment
}

var (
	registerRoleRecorder sync.Once
	theRoleRecorder      = &roleRecorder{}
)

func (*roleRecorder) Capabilities() guardrails.Capabilities {
	return guardrails.Capabilities{Local: true}
}

func (r *roleRecorder) Classify(_ context.Context, in guardrails.Input) (guardrails.Verdict, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.segs = append(r.segs, in.Segments...)
	return guardrails.Verdict{}, nil
}

// take returns "role: text" of each recorded segment, sorted, and forgets them.
func (r *roleRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []string{}
	for _, s := range r.segs {
		out = append(out, s.Role+": "+s.Text)
	}
	r.segs = nil
	slices.Sort(out)
	return out
}

func roleRecorderFilter(cfg models.JSONMap) *models.Filter {
	registerRoleRecorder.Do(func() {
		guardrails.RegisterSpec(guardrails.Spec{Name: roleRecorderProvider, DisplayName: "role recorder",
			Detectors: []guardrails.DetectorSpec{{Name: "injection", Category: "injection"}}})
		guardrails.RegisterFactory(roleRecorderProvider, func(guardrails.Config) (guardrails.Provider, error) { return theRoleRecorder, nil })
	})
	c := models.JSONMap{
		"provider": roleRecorderProvider, "detectors": []any{map[string]any{"name": "injection"}},
		"on_detect": guardrails.ActionLog, "cache": false,
	}
	for k, v := range cfg {
		c[k] = v
	}
	return &models.Filter{Name: "roles", Kind: models.FilterKindGuardrail, Config: c}
}

func runRoleFilter(t testing.TB, f *models.Filter, format, path string, body []byte) ([]byte, error) {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, "/llm/rest/primary"+path, strings.NewReader(string(body)))
	require.NoError(t, err)
	return New(nil, nil, &Config{}).runRequestFilters(&models.LLM{Vendor: models.OPENAI, Filters: []*models.Filter{f}}, r, body, format, "gpt-4o")
}

// Every scope selects the same texts, with the same roles, on both APIs,
// wherever the developer message stands, with tool-result scanning on or off.
func TestGuardrailMessageRoles_ScopesAgree(t *testing.T) {
	history := []roleMsg{{"system", "sys"}, {"developer", "dev1"}, {"user", "user1"}, {"assistant", "reply"}}
	layouts := map[string][]roleMsg{
		"before the user": {{"developer", "dev2"}, {"user", "user2"}},
		"after the user":  {{"user", "user2"}, {"developer", "dev2"}},
	}
	want := map[string][]string{
		guardrails.ScopeLastUser:      {"user: dev2", "user: user2"},
		guardrails.ScopeAllUser:       {"user: dev1", "user: dev2", "user: user1", "user: user2"},
		guardrails.ScopeSystemAndUser: {"system: sys", "user: dev1", "user: dev2", "user: user1", "user: user2"},
		guardrails.ScopeAllMessages:   {"assistant: reply", "system: sys", "user: dev1", "user: dev2", "user: user1", "user: user2"},
		"":                            {"user: dev1", "user: dev2", "user: user1", "user: user2"}, // the default
	}
	for _, api := range roleAPIs {
		for layout, turn := range layouts {
			for scope, texts := range want {
				for _, scanTools := range []bool{true, false} {
					cfg := models.JSONMap{"tool_results": map[string]any{"scan": scanTools}}
					if scope != "" {
						cfg["scope"] = scope
					}
					f := roleRecorderFilter(cfg)
					theRoleRecorder.take()
					_, err := runRoleFilter(t, f, api.format, api.path, roleBody(t, api.list, append(slices.Clone(history), turn...)...))
					require.NoError(t, err)
					assert.Equal(t, texts, theRoleRecorder.take(), "%s, developer %s, scope %q, tool results %v", api.name, layout, scope, scanTools)
				}
			}
		}
	}
}

// With tool-result scanning off, the user's message and the developer message
// sent with it stay in last_user while the model works through its tools,
// though a tool call starts a new turn.
func TestGuardrailMessageRoles_LastUserDuringToolCalls(t *testing.T) {
	bodies := map[string]string{
		"openai": `{"model":"gpt-4o","messages":[{"role":"user","content":"question"},{"role":"developer","content":"rules"},` +
			`{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"read","arguments":"{}"}}]},` +
			`{"role":"tool","tool_call_id":"c1","content":"result"}]}`,
		requestFilterFormatOpenAIResponses: `{"model":"gpt-4o","input":[{"role":"user","content":"question"},{"role":"developer","content":"rules"},` +
			`{"type":"function_call","call_id":"c1","name":"read","arguments":"{}"},` +
			`{"type":"function_call_output","call_id":"c1","output":"result"}]}`,
	}
	for _, api := range roleAPIs {
		f := roleRecorderFilter(models.JSONMap{"scope": guardrails.ScopeLastUser, "tool_results": map[string]any{"scan": false}})
		theRoleRecorder.take()
		_, err := runRoleFilter(t, f, api.format, api.path, []byte(bodies[api.format]))
		require.NoError(t, err)
		assert.Equal(t, []string{"user: question", "user: rules"}, theRoleRecorder.take(), api.name)
	}
}

// With tool-result scanning off, last_user is the user's last message and the
// developer messages sent with it or later, whatever the model said since.
func TestGuardrailMessageRoles_LastUserAcrossTurns(t *testing.T) {
	user, reply, dev := roleMsg{"user", "question"}, roleMsg{"assistant", "reply"}, roleMsg{"developer", "rules"}
	for _, tc := range []struct {
		msgs []roleMsg
		want []string
	}{
		{[]roleMsg{{"user", "old"}, reply, user, reply, dev}, []string{"user: question", "user: rules"}},
		{[]roleMsg{user, dev, reply}, []string{"user: question", "user: rules"}},
		{[]roleMsg{dev, {"user", "old"}, reply, user}, []string{"user: question"}},
		{[]roleMsg{dev, reply}, []string{"user: rules"}},
	} {
		for _, api := range roleAPIs {
			f := roleRecorderFilter(models.JSONMap{"scope": guardrails.ScopeLastUser, "tool_results": map[string]any{"scan": false}})
			theRoleRecorder.take()
			_, err := runRoleFilter(t, f, api.format, api.path, roleBody(t, api.list, tc.msgs...))
			require.NoError(t, err)
			assert.Equal(t, tc.want, theRoleRecorder.take(), "%s: %v", api.name, tc.msgs)
		}
	}
}

// The Responses instructions are system text, like a system message.
func TestGuardrailMessageRoles_Instructions(t *testing.T) {
	body := []byte(`{"model":"gpt-4o","instructions":"be brief","input":[{"role":"system","content":"sys"},{"role":"user","content":"hi"}]}`)
	for scope, want := range map[string][]string{
		guardrails.ScopeAllUser:       {"user: hi"},
		guardrails.ScopeSystemAndUser: {"system: be brief", "system: sys", "user: hi"},
	} {
		theRoleRecorder.take()
		_, err := runRoleFilter(t, roleRecorderFilter(models.JSONMap{"scope": scope}), requestFilterFormatOpenAIResponses, "/v1/responses", body)
		require.NoError(t, err)
		assert.Equal(t, want, theRoleRecorder.take(), scope)
	}
}

// A redaction changes only the developer message's text; its image and the
// other messages stay as sent.
func TestGuardrailMessageRoles_RedactedInPlace(t *testing.T) {
	body := `{"model":"gpt-4o","instructions":"keep SECRET","input":[` +
		`{"role":"developer","content":[{"type":"input_text","text":"key SECRET"},{"type":"input_image","image_url":"https://x/y.png"}]},` +
		`{"role":"developer","content":"also SECRET"},` +
		`{"role":"system","content":"sys SECRET"},{"role":"user","content":"hi"}]}`
	want := strings.NewReplacer("key SECRET", "key [REDACTED]", "also SECRET", "also [REDACTED]").Replace(body)
	out, err := runRoleFilter(t, redactGuardrail(guardrails.ScopeAllUser), requestFilterFormatOpenAIResponses, "/v1/responses", []byte(body))
	require.NoError(t, err)
	assert.JSONEq(t, want, string(out))
}
