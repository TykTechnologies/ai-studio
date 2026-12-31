// Package agentident recognises coding agents by the headers they send: which
// agent it is, its version and its native session id.
//
// It runs on every authenticated gateway request, in every edition and
// whether or not agent tracing is on, so it reads headers only and allocates
// nothing when no agent matches. Agent tracing (pkg/agenttrace/declared) uses
// the same detection.
//
// Everything here is untrusted client input. A detected agent labels a
// request (authidentity.AgentTypeDetected, never verified); it never grants or
// raises a limit; may stop a session earlier.
//
// The signals were verified against recorded traffic in
// testdata/agent_tracing/harness.
package agentident

import (
	"net/http"
	"strconv"
	"strings"
)

// Agent type ids, as in the agent_types catalog (models.BuiltinAgentTypes).
const (
	ClaudeCode = "claude_code"
	Codex      = "codex"
	OpenCode   = "opencode"
	Goose      = "goose"
	// Copilot is GitHub Copilot, in the terminal and in VS Code. Only what the
	// terminal client sends is known, so VS Code's requests are not recognised.
	Copilot   = "copilot"
	GeminiCLI = "gemini_cli"
)

const (
	maxVersion   = 64
	maxProduct   = 64
	maxSessionID = 64
)

// Oldest versions whose session headers are verified.
var (
	minClaudeCode = [3]int{2, 1, 0}   // verified 2.1.304, 2.1.355
	minCodex      = [3]int{0, 160, 0} // verified 0.160.1, 0.179.0
	minOpenCode   = [3]int{1, 18, 0}  // verified 1.18.23, 1.19.6, 2.6.6
	minCopilot    = [3]int{1, 0, 129} // verified 1.0.129
	minGeminiCLI  = [3]int{0, 74, 1}  // verified 0.74.1; it sends no session
)

// Agent is a recognised coding agent.
type Agent struct {
	// Type is the agent type id; empty when no agent was recognised.
	Type string
	// Version is empty when the agent sends none (Goose) or sends one that
	// is not a version.
	Version string
	// SignalsVerified reports that this version's session headers are
	// verified. An older or unreadable version is still recognised, but its
	// session headers are not read.
	SignalsVerified bool
}

// Detects reports whether Detect recognises agents of this type.
func Detects(agentType string) bool {
	switch agentType {
	case ClaudeCode, Codex, OpenCode, Goose, Copilot, GeminiCLI:
		return true
	}
	return false
}

// Detect recognises the agent that sent h.
func Detect(h http.Header) Agent {
	ua := h.Get("User-Agent")
	switch {
	case strings.HasPrefix(ua, "claude-cli/"):
		return agent(ClaudeCode, uaVersion(ua), minClaudeCode)
	case isCodex(ua):
		return agent(Codex, uaVersion(ua), minCodex)
	case strings.HasPrefix(ua, "opencode/"):
		return agent(OpenCode, uaVersion(ua), minOpenCode)
	case ua == copilotProduct || strings.HasPrefix(ua, copilotProduct+"/"):
		return agent(Copilot, uaVersion(ua), minCopilot)
	case strings.HasPrefix(ua, "GeminiCLI/") || strings.HasPrefix(ua, "GeminiCLI-"):
		// GeminiCLI-tui/0.74.1/{model} (linux; x64; terminal)
		return agent(GeminiCLI, uaVersion(ua), minGeminiCLI)
	case isCodex(h.Get("Originator")):
		// The User-Agent is another product's (node/22.0.0), and so is its
		// version: Codex's is unknown.
		return Agent{Type: Codex}
	case gooseSession(one(h, "Agent-Session-Id")) != "":
		// Goose sends no User-Agent and no version.
		return Agent{Type: Goose, SignalsVerified: true}
	}
	return Agent{}
}

const (
	copilotProduct = "copilot-agent-runtime"
	geminiProduct  = "geminicli" // in lower case; a client's name can follow a dash
)

// codexProducts are the names Codex's own clients give themselves, in the
// User-Agent's product and in Originator (openai/codex: login's default
// client, otel's metric tags, the TypeScript SDK). The desktop app's start
// with "Codex ". Another client that only starts with "codex" is not Codex.
var codexProducts = map[string]bool{
	"codex": true, "codex_cli_rs": true, "codex_exec": true, "codex-tui": true,
	"codex_vscode": true, "codex_sdk_ts": true, "codex_mcp_server": true,
	"codex_cli": true, "codex-cli": true, "codex-app-server": true, "codex-app-server-sdk": true,
	"codex_desktop": true, "codex_atlas": true, "codex_chatgpt_desktop": true,
}

func isCodex(v string) bool {
	if strings.HasPrefix(v, "Codex ") {
		return true
	}
	name, _, _ := strings.Cut(v, "/")
	return codexProducts[name]
}

func agent(typ, version string, min [3]int) Agent {
	v, ok := parseVersion(version)
	if !ok {
		return Agent{Type: typ}
	}
	return Agent{Type: typ, Version: version, SignalsVerified: !less(v, min)}
}

// SessionID is the agent's native session id in h, or empty.
//
// A Codex or Claude Code sub-agent's requests carry the main session's id;
// an OpenCode or Goose sub-agent has a session of its own. A Goose id is a
// daily counter of one install, so it is unique only together with the App
// or user.
func (a Agent) SessionID(h http.Header) string {
	own, _ := a.Sessions(h, nil)
	return own
}

// Sessions reads the agent's session headers. own is the session the request
// belongs to (SessionID). group is the id agent tracing groups by; it differs
// only for an OpenCode v2 sub-agent, whose requests also name the root
// session, so that a run is one trace. This is the only place that reads
// these headers, so identity and tracing agree on every value.
//
// invalid, when not nil, is called for each header that was sent but cannot
// be used, with the reason: repeated or format.
func (a Agent) Sessions(h http.Header, invalid func(header, reason string)) (own, group string) {
	if !a.SignalsVerified {
		return "", ""
	}
	switch a.Type {
	case ClaudeCode:
		own = sessionHeader(h, "X-Claude-Code-Session-Id", uuid, invalid)
	case Codex:
		// The thread is the session on the main thread's requests.
		own = firstOf(sessionHeader(h, "Session-Id", uuid, invalid), sessionHeader(h, "Thread-Id", uuid, invalid))
	case OpenCode:
		// In v2 only the first names a sub-agent's own session: the others
		// hold the root session. 1.18 sends only the others.
		own = sessionHeader(h, "X-Opencode-Session-Id", openCodeSession, invalid)
		for _, key := range [...]string{"X-Session-Id", "Session-Id", "X-Session-Affinity"} {
			group = firstOf(group, sessionHeader(h, key, openCodeSession, invalid))
		}
		return firstOf(own, group), firstOf(group, own)
	case Goose:
		own = sessionHeader(h, "Agent-Session-Id", gooseSession, invalid)
	case Copilot:
		own = sessionHeader(h, "X-Client-Session-Id", uuid, invalid)
	}
	return own, own
}

// sessionHeader is the id parse makes of the header's only value; at most
// maxSessionID bytes.
func sessionHeader(h http.Header, key string, parse func(string) string, invalid func(header, reason string)) string {
	vs := h[key]
	if len(vs) == 0 || len(vs) == 1 && strings.TrimSpace(vs[0]) == "" {
		return ""
	}
	id, reason := "", "repeated"
	if len(vs) == 1 {
		id, reason = parse(one(h, key)), "format"
	}
	if id == "" && invalid != nil {
		invalid(strings.ToLower(key), reason)
	}
	return id
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// commonClients are User-Agent products that say nothing about the agent:
// they are never sighted, and no custom type can claim them.
var commonClients = map[string]bool{
	// Browsers and API tools.
	"mozilla": true, "opera": true, "curl": true, "wget": true, "httpie": true,
	"postmanruntime": true, "insomnia": true, "bruno-runtime": true,
	// HTTP libraries and runtimes.
	"python-requests": true, "python-httpx": true, "python-urllib": true, "python-urllib3": true,
	"python": true, "aiohttp": true, "go-http-client": true, "node": true, "node-fetch": true,
	"node.js": true, "undici": true, "axios": true, "got": true, "bun": true, "deno": true,
	"okhttp": true, "java": true, "java-http-client": true, "apache-httpclient": true,
	"reactor-netty": true, "reqwest": true, "ruby": true, "faraday": true, "guzzlehttp": true,
	"dart": true, "libcurl": true, "kube-probe": true,
	// Vendor SDKs.
	"openai": true, "asyncopenai": true, "azureopenai": true, "asyncazureopenai": true,
	"anthropic": true, "asyncanthropic": true, "google-genai-sdk": true, "boto3": true,
	"botocore": true, "aws-sdk-js": true, "aws-sdk-go": true, "aws-sdk-go-v2": true,
	"ai-sdk": true, "ai": true,
}

// uaVersion is the version in the User-Agent's first product:
// "claude-cli/2.1.304 (external, cli)" gives 2.1.304. OpenCode v2 puts its
// release channel first: "opencode/latest/2.6.6/cli" gives 2.6.6.
func uaVersion(ua string) string {
	i := strings.IndexByte(ua, '/')
	if i < 0 {
		return ""
	}
	v := ua[i+1:]
	if j := strings.IndexAny(v, " ;("); j >= 0 {
		v = v[:j]
	}
	first, rest, more := strings.Cut(v, "/")
	if _, ok := parseVersion(first); ok || !more {
		return first
	}
	second, _, _ := strings.Cut(rest, "/")
	return second
}

// parseVersion reads major.minor[.patch], ignoring a pre-release or build
// suffix (2.1.304-beta.1).
func parseVersion(v string) ([3]int, bool) {
	var out [3]int
	if v == "" || len(v) > maxVersion || !all(v, isVersionByte) {
		return out, false
	}
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	for i := range out {
		part, rest, more := strings.Cut(v, ".")
		if part == "" || !all(part, isDigit) {
			return out, false // before Atoi, whose error allocates
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return out, false
		}
		out[i] = n
		if !more {
			return out, i > 0
		}
		v = rest
	}
	return out, false // more than three parts
}

func less(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// one is the header's value when it is sent once and is short enough to be
// an id.
func one(h http.Header, key string) string {
	vs := h[key]
	if len(vs) != 1 {
		return ""
	}
	v := strings.TrimSpace(vs[0])
	if len(v) > maxSessionID {
		return ""
	}
	return v
}

// uuid returns v in lower case when it is a UUID, else "".
func uuid(v string) string {
	if len(v) != 36 {
		return ""
	}
	for i := 0; i < len(v); i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if v[i] != '-' {
				return ""
			}
		} else if !isHex(v[i]) {
			return ""
		}
	}
	return strings.ToLower(v)
}

// openCodeSession returns v when it is ses_ and 8 or more letters and digits,
// else "".
func openCodeSession(v string) string {
	if id, ok := strings.CutPrefix(v, "ses_"); ok && len(id) >= 8 && all(id, isAlnum) {
		return v
	}
	return ""
}

// gooseSession returns v when it is a date and a counter, 20261222_1, else "".
func gooseSession(v string) string {
	if len(v) >= 10 && v[8] == '_' && all(v[:8], isDigit) && all(v[9:], isDigit) {
		return v
	}
	return ""
}

func isProduct(v string) bool {
	return v != "" && len(v) <= maxProduct && all(v, func(b byte) bool {
		return isAlnum(b) || b == '-' || b == '_' || b == '.'
	})
}

func all(v string, ok func(byte) bool) bool {
	for i := 0; i < len(v); i++ {
		if !ok(v[i]) {
			return false
		}
	}
	return true
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }
func isHex(b byte) bool   { return isDigit(b) || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F' }
func isAlnum(b byte) bool { return isDigit(b) || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }
func isVersionByte(b byte) bool {
	return isAlnum(b) || b == '.' || b == '-' || b == '+' || b == '_'
}
