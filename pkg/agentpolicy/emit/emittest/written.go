package emittest

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

// sections has policies of one section each, without its enforcement: every
// field alone, its empty values, and fields that depend on each other.
var sections = map[string][]string{
	"gateway": {
		`"base_urls":{"anthropic":"https://gw.example.com/a"}`, `"base_urls":{"openai":"https://gw.example.com/o"}`,
		`"base_urls":{"openai_responses":"https://gw.example.com/v1"}`, `"base_urls":{"google_ai":"https://gw.example.com/g"}`,
		`"base_urls":{"anthropic":"https://gw.example.com/a","openai_responses":"https://gw.example.com/v1"},"internal_networks":["11.0.0.0/8"]`,
	},
	"credential": {`"mode":"gateway_login"`, `"mode":"helper"`, `"mode":"oauth"`, `"mode":"static"`},
	"models": {
		``, `"allow":["a"]`, `"allow":["best"]`, `"allow":["a#b"]`, `"deny":["a"]`, `"deny":["best"]`,
		`"default":"a"`, `"default":"best"`, `"default":"a#b"`, `"allow":["a"],"deny":["b"],"default":"a"`,
	},
	"mcp": {
		``, `"allow":[]`, `"allow":[{"name":"a"}]`, `"allow":[{"name":"a.b"}]`, `"allow":[{"url":"https://a.example.com/*"}]`, `"allow":[{"command":["a"]}]`,
		`"allow":[{"name":"a","url":"https://a.example.com/*"}]`, `"allow":[{"name":"a","command":["b"]}]`,
		`"deny":[]`, `"deny":[{"name":"a"}]`, `"deny":[{"name":"claude.ai Slack"}]`, `"deny":[{"url":"https://a.example.com/${B}"}]`, `"deny":[{"command":["a"]}]`,
		`"required":[]`, `"required":[{"name":"a","url":"https://a.example.com/mcp"}]`, `"required":[{"name":"a","command":["b"]}]`,
		`"required":[{"name":"a","url":"https://a.example.com/mcp"}],"deny":[{"name":"a"}]`,
		`"required":[{"name":"a","url":"https://a.example.com/mcp"}],"deny":[{"url":"https://a.example.com/*"}]`,
		`"allow":[{"name":"a"}],"deny":[{"name":"a"}]`, `"allow":[{"name":"a"}],"deny":[{"name":"b"}]`, `"allow":[],"deny":[{"url":"https://b.example.com/*"}]`,
		`"allow":[{"name":"a"}],"mode":"log_only"`, `"deny":[{"url":"https://a.example.com/*"}],"mode":"log_only"`,
	},
	"permissions":    permissionLists(),
	"tool_rules":     {`"rules":[]`, `"rules":[{"id":"a","rule":"shell:rm *","outcome":"deny"}]`},
	"hooks":          {`"commands":[]`, `"commands":[{"event":"stop","command":"x"}]`},
	"client_version": {`"min":"2.1.300"`, `"max":"2.2.0"`},
	"telemetry": {
		`"enabled":false`, `"enabled":true`, `"enabled":true,"log_prompts":true`, `"enabled":true,"endpoint":"https://otel.example.com"`,
		`"enabled":true,"endpoint":"https://otel.example.com","log_prompts":true`, `"enabled":false,"endpoint":"https://otel.example.com","log_prompts":true`,
	},
	"sandbox": sandboxes(),
	"headers": {``, `"hints":true`, `"project":true`, `"agent_type":true`, `"hints":false,"project":false,"agent_type":false`},
}

func permissionLists() []string {
	out := []string{``, `"allow":[],"ask":[],"deny":[]`}
	for _, list := range []string{"allow", "ask", "deny"} {
		out = append(out, `"`+list+`":[]`)
		for _, rule := range []string{"shell:*", "shell:rm *", "shell:a:b", "shell:a | b", "read:**", "read:~/.ssh/**", "read:src/*.go", "write:/etc/**", "mcp:a/*", "mcp:a.b/c", "mcp:*/*"} {
			out = append(out, `"`+list+`":["`+rule+`"]`)
		}
	}
	return out
}

func sandboxes() []string {
	var out []string
	for _, mode := range []string{"off", "read_only", "workspace_write"} {
		for _, network := range []string{``, `,"network":{}`, `,"network":{"allow":[]}`, `,"network":{"allow":["a.com"]}`, `,"network":{"deny":["b.com"]}`, `,"network":{"allow":["a.com"],"deny":["b.com"]}`} {
			out = append(out, `"mode":"`+mode+`"`+network)
		}
	}
	return out
}

// gateways are what a section is compiled next to. Headers, for one, need a
// gateway.
var gateways = map[string]string{
	"alone": ``,
	"with a gateway": `"gateway":{"base_urls":{"anthropic":"https://gw.example.com/a","openai_responses":"https://gw.example.com/v1"}},` +
		`"credential":{"mode":"helper"}`,
	// Each format alone: an agent may not use it.
	"with an anthropic gateway":        `"gateway":{"base_urls":{"anthropic":"https://gw.example.com/a"}}`,
	"with an openai gateway":           `"gateway":{"base_urls":{"openai":"https://gw.example.com/o"}}`,
	"with an openai_responses gateway": `"gateway":{"base_urls":{"openai_responses":"https://gw.example.com/v1"}}`,
	"with a google_ai gateway":         `"gateway":{"base_urls":{"google_ai":"https://gw.example.com/g"}}`,
}

// Unenforced is in the error for a locked entry that the agent does not
// enforce.
const Unenforced = "the policy locks entries that"

// Exceptions are what Written accepts of an emitter.
type Exceptions struct {
	// Refusals are parts of the errors with which it refuses a policy.
	Refusals []string
	// Always are fields whose value is in the settings whatever the policy
	// says.
	Always map[emit.Delivery][]emit.Field
}

// Written requires of each section, locked and as a default, alone and next
// to a gateway that is not locked, that every field it sets is in the
// settings or in a warning that says it is not, and that a lock changes the
// settings or is in a warning. inputs are as for EmptyLists.
func Written(t *testing.T, r *emit.Registry, but Exceptions, inputs ...emit.Input) {
	t.Helper()
	require.NotEmpty(t, inputs)
	for _, f := range emit.Fields() {
		require.Contains(t, sections, f.Section(), "policies to test")
	}
	// compile returns nil for a policy that is refused.
	compile := func(t *testing.T, in emit.Input, doc map[string]any) *emit.Result {
		t.Helper()
		raw, err := json.Marshal(doc)
		require.NoError(t, err)
		in.Policy, err = agentpolicy.Parse(raw)
		require.NoError(t, err, "%s", raw)
		res, err := r.Compile(in)
		if err != nil && slices.ContainsFunc(but.Refusals, func(s string) bool { return strings.Contains(err.Error(), s) }) {
			return nil
		}
		if !assert.NoError(t, err, "%s", raw) {
			return nil
		}
		assert.Empty(t, emit.UndeclaredLists(res), "%s", raw)
		return res
	}
	warned := func(res *emit.Result, match func(emit.Field) bool) bool {
		return slices.ContainsFunc(res.Warnings, func(w emit.Warning) bool { return match(w.Field) })
	}
	// left reports whether a warning says that f is not written, or not all
	// of it.
	left := func(res *emit.Result, f emit.Field) bool {
		return slices.ContainsFunc(res.Warnings, func(w emit.Warning) bool {
			return w.Field == f && slices.Contains([]emit.WarningCode{emit.WarnUnsupported, emit.WarnIgnored, emit.WarnPartial, emit.WarnNotWritten, emit.WarnNotEnforced}, w.Code)
		})
	}
	for _, in := range inputs {
		for beside, gateway := range gateways {
			for section, bodies := range sections {
				if gateway != "" && (section == "gateway" || section == "credential") {
					continue
				}
				for _, body := range bodies {
					t.Run(fmt.Sprintf("%s/%s/%s/%s", in.Delivery, section, beside, body), func(t *testing.T) {
						policy := func(enforcement string) map[string]any {
							var doc map[string]any
							require.NoError(t, json.Unmarshal([]byte(strings.TrimSuffix(`{"schema_version":1,`+gateway, ",")+`}`), &doc))
							var s map[string]any
							require.NoError(t, json.Unmarshal([]byte(`{`+body+`}`), &s), body)
							s["enforcement"] = enforcement
							doc[section] = s
							return doc
						}
						results := map[string]*emit.Result{}
						for _, enforcement := range []string{"default", "lock"} {
							res := compile(t, in, policy(enforcement))
							if res == nil {
								return
							}
							results[enforcement] = res
							for _, f := range fieldsOf(policy(enforcement), section) {
								if slices.Contains(but.Always[in.Delivery], f) || left(res, f) {
									continue
								}
								without := policy(enforcement)
								if mode := without[section].(map[string]any)["mode"]; section == "mcp" && mode == string(agentpolicy.ModeLogOnly) && (f == "mcp.allow" || f == "mcp.deny") {
									// The lists are in no settings, and the mode cannot be without them.
									assert.True(t, warned(res, func(w emit.Field) bool { return w == emit.MCPMode }), "no warning says that %s (%s) blocks nothing", f, enforcement)
									continue
								}
								remove(without, f)
								if other := compile(t, in, without); other != nil {
									assert.NotEqual(t, other.Files, res.Files, "%s (%s) is in no file and in no warning", f, enforcement)
								}
							}
						}
						inSection := func(f emit.Field) bool { return f.Section() == section }
						if !warned(results["default"], inSection) && !warned(results["lock"], inSection) && len(fieldsOf(policy("lock"), section)) > 0 {
							assert.NotEqual(t, results["default"].Files, results["lock"].Files, "the lock changes no file and is in no warning")
						}
					})
				}
			}
		}
	}
}

// fieldsOf returns the fields that section sets in doc, or the section itself
// if it is locked and sets none.
func fieldsOf(doc map[string]any, section string) []emit.Field {
	var out []emit.Field
	for _, f := range emit.Fields() {
		if f.Section() != section {
			continue
		}
		var node any = doc
		for _, key := range strings.Split(string(f), ".") {
			m, _ := node.(map[string]any)
			node = m[key]
		}
		if list, ok := node.([]any); node == nil || node == false && f != "telemetry.enabled" || ok && len(list) == 0 && slices.Contains(sameAsMissing, f) {
			continue
		}
		out = append(out, f)
	}
	if s := doc[section].(map[string]any); len(out) == 0 && s["enforcement"] == "lock" {
		out = append(out, emit.Field(section))
	}
	return out
}

// sameAsMissing are the lists of emptyLists as fields.
var sameAsMissing = []emit.Field{
	"gateway.internal_networks", "mcp.deny", "mcp.required", "permissions.allow", "permissions.ask", "permissions.deny", "sandbox.network.deny",
}

// remove removes a field from doc, and with a required one its section.
func remove(doc map[string]any, f emit.Field) {
	keys := strings.Split(string(f), ".")
	node := doc
	for _, key := range keys[:len(keys)-1] {
		node = node[key].(map[string]any)
	}
	delete(node, keys[len(keys)-1])
	raw, _ := json.Marshal(doc)
	if _, err := agentpolicy.Parse(raw); err != nil {
		delete(doc, f.Section())
	}
}

// HookEvents requires names to have an agent's name for every event that a
// policy can have a hook for.
func HookEvents(t *testing.T, names map[string]string) {
	t.Helper()
	var schema struct {
		Properties struct {
			Hooks struct {
				Properties struct {
					Commands struct {
						Items struct {
							Properties struct{ Event struct{ Enum []string } }
						}
					}
				}
			}
		}
	}
	require.NoError(t, json.Unmarshal(agentpolicy.SchemaV1, &schema))
	events := schema.Properties.Hooks.Properties.Commands.Items.Properties.Event.Enum
	require.NotEmpty(t, events)
	for _, e := range events {
		assert.NotEmpty(t, names[e], e)
	}
	assert.Len(t, names, len(events))
}
