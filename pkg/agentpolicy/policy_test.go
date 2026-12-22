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

// full sets every field.
const full = `{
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
	assert.Equal(t, []string{"gateway", "credential", "models", "mcp", "permissions", "client_version", "sandbox"}, p.Locked())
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
		"two ways to match MCP": {`{"schema_version":1,"mcp":{"allow":[{"name":"a","url":"https://a"}]}}`, "mcp.allow"},
		"required without how":  {`{"schema_version":1,"mcp":{"required":[{"name":"a"}]}}`, "mcp.required"},
		"required twice":        {`{"schema_version":1,"mcp":{"required":[{"name":"a","url":"https://a"},{"name":"a","command":["b"]}]}}`, "listed twice"},
		"bad MCP URL":           {`{"schema_version":1,"mcp":{"deny":[{"url":"a"}]}}`, "mcp.deny[0].url"},
		"bad rule":              {`{"schema_version":1,"permissions":{"deny":["read:../x"]}}`, "permissions.deny"},
		"unknown hook event":    {`{"schema_version":1,"hooks":{"commands":[{"event":"x","command":"y"}]}}`, "event"},
		"empty version range":   {`{"schema_version":1,"client_version":{}}`, "client_version"},
		"loose version":         {`{"schema_version":1,"client_version":{"min":"2.1"}}`, "client_version.min"},
		"inverted range":        {`{"schema_version":1,"client_version":{"min":"2.1.10","max":"2.1.9"}}`, "above max"},
		"host with a path":      {`{"schema_version":1,"sandbox":{"mode":"off","network":{"allow":["a.com/x"]}}}`, "network.allow"},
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

// A document that is refused costs time in proportion to its size, and the
// error stays short. The work is counted as allocated bytes, not time.
func TestParse_RefusingIsCheap(t *testing.T) {
	list := func(format, item string) func(int) []byte {
		return func(n int) []byte {
			return fmt.Appendf(nil, format, strings.TrimSuffix(strings.Repeat(item+",", n), ","))
		}
	}
	for name, doc := range map[string]func(n int) []byte{
		"one rule repeated":   list(`{"schema_version":1,"permissions":{"deny":[%s]}}`, `"shell:a"`),
		"one model repeated":  list(`{"schema_version":1,"models":{"allow":[%s]}}`, `"a"`),
		"one host repeated":   list(`{"schema_version":1,"sandbox":{"mode":"off","network":{"deny":[%s]}}}`, `"a.b"`),
		"wrong type":          list(`{"schema_version":1,"permissions":{"deny":[%s]}}`, `1`),
		"empty hooks":         list(`{"schema_version":1,"hooks":{"commands":[%s]}}`, `{}`),
		"one server repeated": list(`{"schema_version":1,"mcp":{"required":[%s]}}`, `{"name":"a","url":"https://a"}`),
	} {
		work := func(n int) uint64 {
			raw := doc(n)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, err := Parse(raw)
			runtime.ReadMemStats(&after)
			var invalid *ValidationError
			require.ErrorAs(t, err, &invalid, name)
			assert.Len(t, invalid.Problems, maxProblems+1, name)
			assert.Regexp(t, `^and \d+ more$`, invalid.Problems[maxProblems], name)
			return after.TotalAlloc - before.TotalAlloc
		}
		work(10 * maxProblems) // fills the library's caches
		small, large := work(500), work(2000)
		assert.Less(t, large, 8*small, "%s: four times the size took %d times the work", name, large/small)
	}
}
