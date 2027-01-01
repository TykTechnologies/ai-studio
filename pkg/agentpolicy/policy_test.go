package agentpolicy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// full sets every field, except mcp.mode and gateway.base_urls.google_ai.
var full = strings.TrimSuffix(released, "}") + `, "tool_rules": {"enforcement": "lock", "rules": [
  {"id": "no-force-push", "rule": "shell:git push *--force*", "outcome": "deny", "reason": "Force pushes are not allowed.", "mode": "enforce", "on_unavailable": "deny"},
  {"id": "env.files", "rule": "read:**/.env", "outcome": "ask", "mode": "log_only", "on_unavailable": "allow"}
]}}`

// released sets every field from before tool_rules, mcp.mode and
// gateway.base_urls.google_ai.
const released = `{
  "schema_version": 1,
  "gateway": {"enforcement": "lock", "base_urls": {"anthropic": "https://gw.example.com/anthropic", "openai": "https://gw.example.com/openai", "openai_responses": "http://gw.internal:8081/r"}, "internal_networks": ["52.10.0.0/24"]},
  "credential": {"enforcement": "lock", "mode": "gateway_login"},
  "models": {"enforcement": "lock", "allow": ["claude-opus-5-6", "claude-haiku-5-5"], "deny": ["gpt-x"], "default": "claude-haiku-5-5"},
  "mcp": {"enforcement": "lock", "allow": [{"name": "jira"}, {"url": "https://mcp.example.com/x"}, {"command": ["npx", "-y", "<tool>"]}], "deny": [{"name": "bad"}], "required": [{"name": "jira", "url": "https://mcp.example.com/jira"}, {"name": "local", "command": ["tool"]}]},
  "permissions": {"enforcement": "lock", "allow": ["shell:npm test"], "ask": ["shell:git push *"], "deny": ["read:**/.env", "mcp:jira/delete_*"]},
  "hooks": {"enforcement": "default", "commands": [{"event": "pre_tool_use", "command": "/usr/local/bin/tyk-ai hook", "timeout_seconds": 5}]},
  "client_version": {"enforcement": "lock", "min": "2.1.9", "max": "2.1.10"},
  "telemetry": {"enforcement": "default", "enabled": true, "endpoint": "https://otel.example.com", "log_prompts": true},
  "sandbox": {"enforcement": "lock", "mode": "workspace_write", "network": {"allow": ["*.example.com", "localhost"], "deny": ["evil.example.com"]}},
  "headers": {"enforcement": "default", "hints": true, "project": true, "agent_type": true}
}`

func TestParseFull(t *testing.T) {
	p, err := Parse([]byte(full))
	require.NoError(t, err)
	assert.Equal(t, []string{"gateway", "credential", "models", "mcp", "permissions", "tool_rules", "client_version", "sandbox"}, p.Locked())
	content, _, err := p.Canonical()
	require.NoError(t, err)
	assert.JSONEq(t, full, string(content), "every field survives")
}

// Every section in the schema has a field in Policy, listed by sections()
// under the same name: a lock it missed would pass the Community check.
func TestSectionsMatchSchema(t *testing.T) {
	var s struct {
		Properties map[string]struct {
			Properties map[string]any `json:"properties"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(SchemaV1, &s))
	var p Policy
	v := reflect.ValueOf(&p).Elem()
	for i := range v.NumField() {
		if f := v.Field(i); f.Kind() == reflect.Pointer {
			f.Set(reflect.New(f.Type().Elem()))
		}
	}
	got := map[string]bool{}
	for _, sec := range p.sections() {
		got[sec.name] = true
		assert.Contains(t, s.Properties[sec.name].Properties, "enforcement", sec.name)
	}
	assert.Len(t, s.Properties, len(got)+1, "schema_version is the only property that is not a section")
}

func TestCanonical(t *testing.T) {
	sum := func(doc string) string {
		p, err := Parse([]byte(doc))
		require.NoError(t, err)
		content, checksum, err := p.Canonical()
		require.NoError(t, err)
		h := sha256.Sum256(content)
		assert.Equal(t, hex.EncodeToString(h[:]), checksum)
		again, err := Parse(content)
		require.NoError(t, err)
		_, c2, err := again.Canonical()
		require.NoError(t, err)
		assert.Equal(t, checksum, c2, "stable")
		return checksum
	}
	base := sum(`{"schema_version":1,"credential":{"mode":"helper"},"headers":{"hints":true}}`)
	assert.Equal(t, base, sum(` { "headers": {"hints":true,"project":false,"enforcement":"default"}, "credential":{"enforcement":"default","mode":"helper"}, "schema_version":1}`))
	assert.NotEqual(t, base, sum(`{"schema_version":1,"credential":{"mode":"helper","enforcement":"lock"},"headers":{"hints":true}}`))
	assert.NotEqual(t, sum(`{"schema_version":1,"mcp":{}}`), sum(`{"schema_version":1,"mcp":{"allow":[]}}`), "no list allows any server, an empty one none")

	p, err := Parse([]byte(`{"schema_version":1,"hooks":{"commands":[{"event":"stop","command":"a && b <é>"}]}}`))
	require.NoError(t, err)
	content, _, err := p.Canonical()
	require.NoError(t, err)
	assert.Equal(t, `{"hooks":{"commands":[{"command":"a && b <é>","event":"stop"}],"enforcement":"default"},"schema_version":1}`, string(content))
}

// Assignments, tokens and clients carry checksums, so a document from before
// tool_rules and mcp.mode keeps its own. This one is from the code before them.
func TestCanonical_ReleasedChecksum(t *testing.T) {
	const want = "92cbe7322baafe1305c21a85ec9e477b3d8e7b340a20594a50805d8100702897"
	_, content, checksum, err := ParseCanonical([]byte(released))
	require.NoError(t, err)
	assert.Equal(t, want, checksum)
	assert.JSONEq(t, released, string(content))

	// To enforce is what a policy without a mode does.
	_, _, checksum, err = ParseCanonical([]byte(strings.Replace(released, `"mcp": {`, `"mcp": {"mode": "enforce", `, 1)))
	require.NoError(t, err)
	assert.Equal(t, want, checksum)
}

func TestToolRules_Defaults(t *testing.T) {
	p, short, checksum, err := ParseCanonical([]byte(`{"schema_version":1,"tool_rules":{"rules":[{"id":"a","rule":"shell:ls","outcome":"allow"}]}}`))
	require.NoError(t, err)
	assert.Equal(t, []ToolRule{{ID: "a", Rule: "shell:ls", Outcome: RuleAllow, Mode: ModeEnforce, OnUnavailable: UnavailableAllow}}, p.ToolRules.Rules)
	_, long, same, err := ParseCanonical([]byte(`{"schema_version":1,"tool_rules":{"enforcement":"default","rules":[{"id":"a","rule":"shell:ls","outcome":"allow","reason":"","mode":"enforce","on_unavailable":"allow"}]}}`))
	require.NoError(t, err)
	assert.Equal(t, string(short), string(long))
	assert.Equal(t, checksum, same)
}

func TestRequiredFormat(t *testing.T) {
	const rules, logOnly, google = `"tool_rules":{"rules":[]}`, `"mcp":{"allow":[],"mode":"log_only"}`, `"gateway":{"base_urls":{"google_ai":"https://a"}}`
	type required struct {
		format   int
		settings []string
	}
	for doc, want := range map[string]required{
		released: {},
		`{"schema_version":1,"mcp":{"allow":[],"mode":"enforce"}}`:          {},
		`{"schema_version":1,` + rules + `}`:                                {1, []string{"tool_rules"}},
		`{"schema_version":1,` + logOnly + `}`:                              {1, []string{"mcp.mode"}},
		`{"schema_version":1,` + google + `}`:                               {3, []string{"gateway.base_urls.google_ai"}},
		`{"schema_version":1,` + rules + `,` + logOnly + `,` + google + `}`: {3, []string{"tool_rules", "mcp.mode", "gateway.base_urls.google_ai"}},
	} {
		p, err := Parse([]byte(doc))
		require.NoError(t, err, doc)
		format, settings := p.RequiredFormat()
		assert.Equal(t, want, required{format, settings}, doc)
		assert.LessOrEqual(t, format, Format, "this build reads it")
	}
}

// Policies from before a new setting keep their content and checksum, which
// is what is published, signed and compared.
func TestReleasedChecksum(t *testing.T) {
	for doc, want := range map[string]string{
		released: "92cbe7322baafe1305c21a85ec9e477b3d8e7b340a20594a50805d8100702897",
		full:     "31a50f03fcc09cadc2249564d0d875281c9637703ae5d4e5ec25ec93018e3998",
	} {
		_, content, checksum, err := ParseCanonical([]byte(doc))
		require.NoError(t, err)
		assert.Equal(t, want, checksum, "%s", content)
	}
}

// Every wire format that the schema has gets the checks of the others, and one
// that builds of Format 2 refuse says so in RequiredFormat.
func TestWireFormats(t *testing.T) {
	var schema struct {
		Properties struct {
			Gateway struct {
				Properties struct {
					BaseURLs struct{ Properties map[string]any } `json:"base_urls"`
				}
			}
		}
	}
	require.NoError(t, json.Unmarshal(SchemaV1, &schema))
	formats := schema.Properties.Gateway.Properties.BaseURLs.Properties
	require.Len(t, formats, 4)
	policy := func(format, address string) string {
		return `{"schema_version":1,"gateway":{"enforcement":"lock","base_urls":{"` + format + `":"` + address + `"}}}`
	}
	for format := range formats {
		p, err := Parse([]byte(policy(format, "https://gw.example.com/x")))
		require.NoError(t, err, format)
		assert.Equal(t, map[string]string{format: "https://gw.example.com/x"}, p.Gateway.BaseURLs)
		assert.Equal(t, []string{"gateway"}, p.Locked())
		needed, settings := p.RequiredFormat()
		if strings.Contains(released, `"`+format+`"`) {
			assert.Zero(t, needed, format)
		} else {
			assert.Greater(t, needed, 2, "%s: builds from before it refuse it", format)
			assert.Equal(t, []string{"gateway.base_urls." + format}, settings)
		}
		for address, problem := range map[string]string{
			"ftp://gw.example.com":                "not an http or https URL",
			"/x":                                  "not an http or https URL",
			"https://user:hunter2@gw.example.com": "must not contain credentials",
			"https://gw.example.com/?key=hunter2": "query or fragment",
			"https://gw.example.com/#hunter2":     "query or fragment",
			"":                                    "base_urls",
		} {
			_, err := Parse([]byte(policy(format, address)))
			var invalid *ValidationError
			require.ErrorAs(t, err, &invalid, "%s %s", format, address)
			assert.Contains(t, invalid.Error(), problem)
			assert.Contains(t, invalid.Error(), format)
			assert.NotContains(t, invalid.Error(), "hunter2")
		}
	}
}

func TestParseRefuses(t *testing.T) {
	for name, c := range map[string]struct{ doc, msg string }{
		"not JSON":              {`{`, "not valid JSON"},
		"two documents":         {`{"schema_version":1} {}`, "not valid JSON"},
		"not an object":         {`[]`, "Invalid type"},
		"too large":             {`{"schema_version":1,"x":"` + strings.Repeat("a", MaxSize) + `"}`, "larger than"},
		"repeated section":      {`{"schema_version":1,"gateway":{"base_urls":{"evil":"javascript:x"}},"gateway":{"base_urls":{"openai":"https://b"}}}`, "gateway: the key is set twice"},
		"repeated, one invalid": {`{"schema_version":1,"client_version":{"max":"garbage"},"client_version":{"min":"0.0.0"}}`, "client_version: the key is set twice"},
		"repeated field":        {`{"schema_version":1,"credential":{"enforcement":"bogus","mode":"helper","enforcement":"lock"}}`, "credential.enforcement: the key"},
		"repeated deeper":       {`{"schema_version":1,"sandbox":{"mode":"off","network":{"allow":["not a host!!"],"allow":[]}}}`, "sandbox.network.allow: the key"},
		"repeated in a list":    {`{"schema_version":1,"mcp":{"deny":[{"name":"a"},{"name":"b","name":"c"}]}}`, "mcp.deny.name: the key"},
		"repeated after a list": {`{"schema_version":1,"mcp":{"deny":[{"name":"a"}],"deny":[]}}`, "mcp.deny: the key"},
		"repeated, escaped":     {`{"schema_version":1,"headers":{},"\u0068eaders":{}}`, "headers: the key"},
		"repeated version":      {`{"schema_version":1,"schema_version":1}`, "schema_version: the key"},
		"no version":            {`{}`, "schema_version"},
		"unknown version":       {`{"schema_version":2}`, "schema_version"},
		"unknown section":       {`{"schema_version":1,"modles":{}}`, "modles"},
		"other case":            {`{"schema_version":1,"Models":{"allow":["a"]}}`, "Models"},
		"unknown field":         {`{"schema_version":1,"credential":{"mode":"static","key":"x"}}`, "key"},
		"unknown enforcement":   {`{"schema_version":1,"headers":{"enforcement":"force"}}`, "enforcement"},
		"unknown mode":          {`{"schema_version":1,"credential":{"mode":"magic"}}`, "mode"},
		"empty model list":      {`{"schema_version":1,"models":{"allow":[]}}`, "models.allow"},
		"allowed and denied":    {`{"schema_version":1,"models":{"allow":["a"],"deny":["a"]}}`, "both allowed and denied"},
		"default not allowed":   {`{"schema_version":1,"models":{"allow":["a"],"default":"b"}}`, "not an allowed model"},
		"default denied":        {`{"schema_version":1,"models":{"deny":["b"],"default":"b"}}`, "not an allowed model"},
		"relative URL":          {`{"schema_version":1,"gateway":{"base_urls":{"anthropic":"/x"}}}`, "not an http or https URL"},
		"other scheme":          {`{"schema_version":1,"gateway":{"base_urls":{"openai":"ftp://a/x"}}}`, "not an http or https URL"},
		"query":                 {`{"schema_version":1,"gateway":{"base_urls":{"openai_responses":"https://a/x?k=v"}}}`, "query or fragment"},
		"unknown wire format":   {`{"schema_version":1,"gateway":{"base_urls":{"smtp":"https://a"}}}`, "smtp"},
		"no wire format":        {`{"schema_version":1,"gateway":{"base_urls":{}}}`, "base_urls"},
		"block too wide":        {`{"schema_version":1,"gateway":{"base_urls":{"openai":"https://a"},"internal_networks":["0.0.0.0/0"]}}`, "IPv4 block"},
		"block with host bits":  {`{"schema_version":1,"gateway":{"base_urls":{"openai":"https://a"},"internal_networks":["10.0.0.1/8"]}}`, "IPv4 block"},
		"IPv6 block":            {`{"schema_version":1,"gateway":{"base_urls":{"openai":"https://a"},"internal_networks":["fd00::/8"]}}`, "IPv4 block"},
		"MCP URL and command":   {`{"schema_version":1,"mcp":{"allow":[{"url":"https://a","command":["b"]}]}}`, "mcp.allow"},
		"empty MCP entry":       {`{"schema_version":1,"mcp":{"allow":[{}]}}`, "mcp.allow"},
		"allowed with a space":  {`{"schema_version":1,"mcp":{"allow":[{"name":"a b"}]}}`, "mcp.allow"},
		"two ways to deny MCP":  {`{"schema_version":1,"mcp":{"deny":[{"name":"a","url":"https://a"}]}}`, "mcp.deny"},
		"denied without name":   {`{"schema_version":1,"mcp":{"deny":[{"name":""}]}}`, "mcp.deny"},
		"space around a name":   {`{"schema_version":1,"mcp":{"deny":[{"name":"a\u00a0"}]}}`, "mcp.deny[0].name"},
		"control character":     {`{"schema_version":1,"mcp":{"deny":[{"name":"a"},{"name":"a\tb"}]}}`, "mcp.deny[1].name"},
		"required without how":  {`{"schema_version":1,"mcp":{"required":[{"name":"a"}]}}`, "mcp.required"},
		"required twice":        {`{"schema_version":1,"mcp":{"required":[{"name":"a","url":"https://a"},{"name":"a","command":["b"]}]}}`, "listed twice"},
		"bad MCP URL":           {`{"schema_version":1,"mcp":{"deny":[{"url":"a"}]}}`, "mcp.deny[0].url"},
		"bad rule":              {`{"schema_version":1,"permissions":{"deny":["read:../x"]}}`, "permissions.deny"},
		"unknown hook event":    {`{"schema_version":1,"hooks":{"commands":[{"event":"x","command":"y"}]}}`, "event"},
		"empty version range":   {`{"schema_version":1,"client_version":{}}`, "client_version"},
		"loose version":         {`{"schema_version":1,"client_version":{"min":"2.1"}}`, "client_version.min"},
		"inverted range":        {`{"schema_version":1,"client_version":{"min":"2.1.10","max":"2.1.9"}}`, "above max"},
		"host with a path":      {`{"schema_version":1,"sandbox":{"mode":"off","network":{"allow":["a.com/x"]}}}`, "network.allow"},
		"tool rules, no list":   {`{"schema_version":1,"tool_rules":{}}`, "tool_rules: rules"},
		"unknown MCP mode":      {`{"schema_version":1,"mcp":{"mode":"ask"}}`, "mcp.mode"},
		"log only, no list":     {`{"schema_version":1,"mcp":{"mode":"log_only","deny":[]}}`, "mcp.mode: "},
		"rule does not parse":   {`{"schema_version":1,"tool_rules":{"rules":[{"id":"ok","rule":"shell:a","outcome":"deny"},{"id":"x","rule":"read:../x","outcome":"deny"}]}}`, "tool_rules.rules[1].rule: "},
		"rule id twice":         {`{"schema_version":1,"tool_rules":{"rules":[{"id":"ok","rule":"shell:a","outcome":"deny"},{"id":"ok","rule":"shell:b","outcome":"deny"}]}}`, "tool_rules.rules[1].id: \"ok\" is used twice"},
		"rule id with an @":     {`{"schema_version":1,"tool_rules":{"rules":[{"id":"ok","rule":"shell:a","outcome":"deny"},{"id":"a@1","rule":"shell:b","outcome":"deny"}]}}`, "tool_rules.rules.1.id"},
		"rule without id":       {`{"schema_version":1,"tool_rules":{"rules":[{"id":"ok","rule":"shell:a","outcome":"deny"},{"rule":"shell:b","outcome":"deny"}]}}`, "tool_rules.rules.1: id"},
		"rule without outcome":  {`{"schema_version":1,"tool_rules":{"rules":[{"id":"ok","rule":"shell:a","outcome":"deny"},{"id":"x","rule":"shell:b"}]}}`, "tool_rules.rules.1: outcome"},
		"unknown outcome":       {`{"schema_version":1,"tool_rules":{"rules":[{"id":"ok","rule":"shell:a","outcome":"deny"},{"id":"x","rule":"shell:b","outcome":"block"}]}}`, "tool_rules.rules.1.outcome"},
		"unknown rule mode":     {`{"schema_version":1,"tool_rules":{"rules":[{"id":"ok","rule":"shell:a","outcome":"deny"},{"id":"x","rule":"shell:b","outcome":"deny","mode":"off"}]}}`, "tool_rules.rules.1.mode"},
		"allow, or else deny":   {`{"schema_version":1,"tool_rules":{"rules":[{"id":"ok","rule":"shell:a","outcome":"deny"},{"id":"x","rule":"shell:b","outcome":"allow","on_unavailable":"deny"}]}}`, "tool_rules.rules[1].on_unavailable: "},
		"ask, or else deny":     {`{"schema_version":1,"tool_rules":{"rules":[{"id":"ok","rule":"shell:a","outcome":"deny"},{"id":"x","rule":"shell:b","outcome":"ask","on_unavailable":"deny"}]}}`, "tool_rules.rules[1].on_unavailable: "},
		"logged, or else deny":  {`{"schema_version":1,"tool_rules":{"rules":[{"id":"ok","rule":"shell:a","outcome":"deny"},{"id":"x","rule":"shell:b","outcome":"deny","mode":"log_only","on_unavailable":"deny"}]}}`, "tool_rules.rules[1].on_unavailable: "},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := Parse([]byte(c.doc))
			var invalid *ValidationError
			require.ErrorAs(t, err, &invalid)
			assert.Nil(t, p)
			assert.Contains(t, err.Error(), c.msg)
		})
	}
}

// What Parse accepts is stored as Canonical and parsed again later, so that
// has to be valid too and mean the same.
func FuzzCanonicalParsesAgain(f *testing.F) {
	f.Add([]byte(full))
	f.Add([]byte(`{"schema_version":1}`))
	f.Add([]byte(`{"schema_version":1,"mcp":{"allow":[],"mode":"log_only"},"tool_rules":{"rules":[]}}`))
	f.Add([]byte(`{"schema_version":1,"gateway":{"base_urls":{"evil":"x"}},"gateway":{"base_urls":{"openai":"https://b"}}}`))
	f.Add([]byte(`{"schema_version":1,"mcp":{"allow":[]},"sandbox":{"mode":"off","network":{"allow":[]}},"headers":{"hints":false}}`))
	f.Fuzz(func(t *testing.T, doc []byte) {
		p, err := Parse(doc)
		if err != nil {
			return
		}
		content, checksum, err := p.Canonical()
		require.NoError(t, err)
		again, err := Parse(content)
		require.NoError(t, err, "%s", content)
		_, c2, err := again.Canonical()
		require.NoError(t, err)
		assert.Equal(t, checksum, c2)
	})
}

func TestParseNeverQuotesURLCredentials(t *testing.T) {
	_, err := Parse([]byte(`{"schema_version":1,"telemetry":{"enabled":true,"endpoint":"https://u:hunter2@otel.example.com"}}`))
	require.ErrorContains(t, err, "must not contain credentials")
	assert.NotContains(t, err.Error(), "hunter2")
}

// allocated parses doc, which must be refused, and returns the bytes that
// took. It stands for the work done, which time on a busy machine does not.
func allocated(t *testing.T, name string, doc []byte) (uint64, *ValidationError) {
	t.Helper()
	require.LessOrEqual(t, len(doc), MaxSize, name)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := Parse(doc)
	runtime.ReadMemStats(&after)
	var invalid *ValidationError
	require.ErrorAs(t, err, &invalid, name)
	return after.TotalAlloc - before.TotalAlloc, invalid
}

// items is a policy with item n times where format has its %s.
func items(format, item string, n int) []byte {
	return fmt.Appendf(nil, format, strings.TrimSuffix(strings.Repeat(item+",", n), ","))
}

const denyRules = `{"schema_version":1,"permissions":{"deny":[%s]}}`

// Within the limits, refusing a document takes work in proportion to its
// size, and the error stays short.
func TestParse_RefusingIsLinear(t *testing.T) {
	for name, c := range map[string]struct{ format, item string }{
		"one rule repeated":   {denyRules, `"shell:a"`},
		"one model repeated":  {`{"schema_version":1,"models":{"allow":[%s]}}`, `"a"`},
		"one host repeated":   {`{"schema_version":1,"sandbox":{"mode":"off","network":{"deny":[%s]}}}`, `"a.b"`},
		"wrong type":          {denyRules, `1`},
		"empty hooks":         {`{"schema_version":1,"hooks":{"commands":[%s]}}`, `{}`},
		"one server repeated": {`{"schema_version":1,"mcp":{"required":[%s]}}`, `{"name":"a","url":"https://a"}`},
	} {
		work := func(n int) uint64 {
			w, invalid := allocated(t, name, items(c.format, c.item, n))
			assert.Len(t, invalid.Problems, maxProblems+1, name)
			assert.Regexp(t, `^and \d+ more$`, invalid.Problems[maxProblems], name)
			return w
		}
		work(10 * maxProblems) // fills the library's caches
		small, large := work(500), work(2000)
		assert.Less(t, large, 8*small, "%s: four times the size took %d times the work", name, large/small)
	}
}

// The largest documents of every shape are refused cheaply, and the error
// names the limit.
func TestParse_Limits(t *testing.T) {
	const (
		tooDeep   = "nested more than 16 levels"
		tooMany   = "more than 10000 values"
		badNumber = "whole numbers"
		longKey   = "a key is longer than 64 bytes"
	)
	key := strings.Repeat("k", 19)
	nested := func(levels int) string {
		return strings.Repeat(`{"`+key+`":`, levels) + "1" + strings.Repeat("}", levels)
	}
	var wide strings.Builder // unknown sections, each an object of objects
	for i := range 2000 {
		fmt.Fprintf(&wide, `,"s%d":{"a":{"b":1,"c":{}},"d":{"e":{}},"f":{}}`, i)
	}
	// An object with n keys, itself under a key of the given length.
	under := func(length, n int) []byte {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, `,"%d":1`, i)
		}
		return fmt.Appendf(nil, `{"%s":{%s}}`, strings.Repeat("k", length), b.String()[1:])
	}
	for name, tc := range map[string]struct {
		doc  []byte
		want string
	}{
		"keys under a long key": {under(150_000, 9_900), longKey},
		"a key over the limit":  {under(maxKey+1, 1), longKey},
		"a key at the limit":    {under(maxKey, 1), "schema_version is required"},
		"repeated items":        {items(denyRules, `"shell:a"`, 25_000), tooMany},
		"nested objects":        {[]byte(nested(9_990)), tooDeep},
		"nested lists":          {[]byte(strings.Repeat("[", 9_990) + strings.Repeat("]", 9_990)), tooDeep},
		"wide nested objects":   {[]byte(`{"schema_version":1` + wide.String() + `}`), tooMany},
		"nested in every item":  {items(denyRules, nested(20), 400), tooDeep},
		"empty objects":         {items(`{"schema_version":1,"hooks":{"commands":[%s]}}`, `{}`, 80_000), tooMany},
		"numbers":               {items(denyRules, `1e999999`, 28_000), badNumber},
		"numbers, negative":     {items(denyRules, `1e-999999`, 25_000), badNumber},
		"one long number":       {items(denyRules, strings.Repeat("9", 200_000), 1), badNumber},
		"a number that panics":  {[]byte(`{"schema_version":1e9999}`), badNumber},
		"a fraction":            {[]byte(`{"schema_version":1.0}`), badNumber},
		"just within the limit": {items(denyRules, `"shell:a"`, maxValues-10), "must be unique"},
	} {
		w, invalid := allocated(t, name, tc.doc)
		assert.Contains(t, invalid.Problems[0], tc.want, name)
		assert.Less(t, w, uint64(32<<20), "%s: bytes allocated", name)
	}

	// Real policies are far below the limits. This is one of 5000 rules.
	var rules strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&rules, `,"read:src/%d/**"`, i)
	}
	p, err := Parse(fmt.Appendf(nil, denyRules, rules.String()[1:]))
	require.NoError(t, err)
	assert.Len(t, p.Permissions.Deny, 5000)
	assert.Empty(t, scan([]byte(full)))
}

// What Parse accepts it also accepts in canonical form, which is stored.
func TestParse_CanonicalFormIsAccepted(t *testing.T) {
	doc := func(rules int) []byte {
		var b strings.Builder
		for i := range rules {
			fmt.Fprintf(&b, `,"r:%d"`, i)
		}
		return fmt.Appendf(nil, `{"schema_version":1,"headers":{},"telemetry":{"enabled":true},"models":{"allow":[%s]}}`, b.String()[1:])
	}
	accepted, refused := 0, 0
	for n := maxValues - 20; n <= maxValues; n++ {
		p, err := Parse(doc(n))
		if err != nil {
			want := "invalid agent policy: with its defaults filled in, the document has more than 10000 values"
			if n+7 > maxValues {
				want = "invalid agent policy: the document has more than 10000 values"
			}
			assert.EqualError(t, err, want, "%d rules", n)
			refused++
			continue
		}
		accepted++
		content, _, err := p.Canonical()
		require.NoError(t, err)
		_, err = Parse(content)
		assert.NoError(t, err, "%d rules", n)
	}
	assert.Positive(t, accepted)
	assert.Positive(t, refused)

	// Written without its defaults it is within MaxSize, with them it is not.
	long := items(`{"schema_version":1,"hooks":{"commands":[%s]}}`, `{"event":"stop","command":"`+strings.Repeat("a", 4000)+`"}`, 65)
	last := `{"event":"stop","command":"` + strings.Repeat("a", MaxSize-len(long)-len(`,{"event":"stop","command":""}`)) + `"}`
	long = append(long[:len(long)-3], ","+last+"]}}"...)
	require.Len(t, long, MaxSize)
	_, err := Parse(long)
	assert.ErrorContains(t, err, "with its defaults filled in")
}

// Each limit holds exactly where it says.
func TestScan_AtTheLimits(t *testing.T) {
	lists := func(n int) string { return strings.Repeat("[", n) + strings.Repeat("]", n) }
	objects := func(n int) string { return strings.Repeat(`{"k":`, n) + "1" + strings.Repeat("}", n) }
	digits := func(n int) string { return strings.Repeat("9", n) }
	for name, tc := range map[string]struct {
		in      func(int) string
		limit   int
		problem string
	}{
		"lists":            {in: lists, limit: maxDepth, problem: "nested more than 16 levels"},
		"objects":          {in: objects, limit: maxDepth, problem: "nested more than 16 levels"},
		"digits":           {in: digits, limit: 18, problem: "at most 18 digits"},
		"negative numbers": {in: func(n int) string { return "-" + digits(n) }, limit: 18, problem: "at most 18 digits"},
		"values":           {in: func(n int) string { return "[1" + strings.Repeat(",1", n-2) + "]" }, limit: maxValues, problem: "more than 10000 values"},
	} {
		assert.Empty(t, scan([]byte(tc.in(tc.limit))), name)
		assert.Contains(t, scan([]byte(tc.in(tc.limit+1))), tc.problem, name)
	}
}

// scan lets nothing pass that it could not read to the end.
func TestScan_InvalidJSON(t *testing.T) {
	for _, doc := range []string{"", " ", "{", `{"a"`, `{"a":`, `{"a":1`, `{"a":1,`, `{"a":1,}`, `{"a" 1}`, "[1", "[1,", "[1 2]", "]", "1 2", "{} {}", "{}x", `{1:2}`, "nope"} {
		assert.Equal(t, notJSON, scan([]byte(doc)), "%q", doc)
	}
}

// Every setting is a field that the emitters know. A field that takes any
// settings of the client could turn off what the policy or the machine locks, tool
// rules above all: it would need checks when a policy is published.
func TestPolicy_HasNoFreeFormSettings(t *testing.T) {
	var walk func(path string, typ reflect.Type)
	walk = func(path string, typ reflect.Type) {
		switch typ.Kind() {
		case reflect.Pointer:
			walk(path, typ.Elem())
		case reflect.Slice:
			walk(path+"[]", typ.Elem())
		case reflect.Struct:
			for i := range typ.NumField() {
				walk(path+"."+typ.Field(i).Name, typ.Field(i).Type)
			}
		case reflect.Map:
			assert.Equal(t, ".Gateway.BaseURLs", path)
		default:
			assert.Contains(t, []reflect.Kind{reflect.String, reflect.Bool, reflect.Int}, typ.Kind(), path)
		}
	}
	walk("", reflect.TypeFor[Policy]())
	_, err := Parse([]byte(`{"schema_version":1,"extra_settings":{"disableAllHooks":true}}`))
	assert.Error(t, err)
}
