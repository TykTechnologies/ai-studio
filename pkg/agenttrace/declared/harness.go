package declared

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
)

// Coding-harness extractors (§4.2 priority 5, bead jyx.52). agentident
// recognises the harness and its version. Each extractor reads only
// the signals verified against recorded traffic in
// testdata/agent_tracing/harness/ and only from the verified version
// onwards; an older version is ignored and counted. Harness ids are
// client-supplied, so they may become the conversation id.
//
// They never keep anything else the harness sends: Claude Code's
// metadata.user_id device_id and account_uuid, and Codex's installation_id,
// are stable per-machine identifiers.

var (
	uuidRe      = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	agentIDRe   = regexp.MustCompile(`^[0-9A-Za-z_-]{1,64}$`)
	openCodeSID = regexp.MustCompile(`^ses_[0-9A-Za-z]{8,64}$`)
)

// maxTurnMetadata bounds the Codex turn-metadata header we parse.
const maxTurnMetadata = 4096

// harnessNames maps the agent types tracing extracts ids for to their
// tracing names, which AGENT_TRACING_HARNESS_SESSION_HEADERS and stored
// traces use. Codex is codex_cli here and codex as an agent type.
var harnessNames = map[string]string{
	agentident.ClaudeCode: HarnessClaudeCode,
	agentident.Codex:      HarnessCodexCLI,
	agentident.OpenCode:   HarnessOpenCode,
}

func (x *Extractor) harnesses(h http.Header, c *collector) {
	r := c.r
	switch x.detect(h, c) {
	case HarnessClaudeCode:
		if s, ok := single(h, "X-Claude-Code-Session-Id", c); ok {
			if uuidRe.MatchString(s) {
				c.session(strings.ToLower(s), HarnessClaudeCode)
			} else {
				c.invalid("x-claude-code-session-id", "format")
			}
		}
		if a, ok := single(h, "X-Claude-Code-Agent-Id", c); ok {
			if agentIDRe.MatchString(a) {
				r.Harness.SubAgentID = a
			} else {
				c.invalid("x-claude-code-agent-id", "format")
			}
		}

	case HarnessCodexCLI:
		for _, key := range []string{"Session-Id", "Thread-Id"} {
			if s, ok := single(h, key, c); ok {
				if uuidRe.MatchString(s) {
					c.session(strings.ToLower(s), HarnessCodexCLI)
				} else {
					c.invalid(strings.ToLower(key), "format")
				}
			}
		}
		if raw, ok := single(h, "X-Codex-Turn-Metadata", c); ok {
			session, turn, ok := codexTurnMetadata(raw)
			if !ok {
				c.invalid("x-codex-turn-metadata", "format")
				break
			}
			c.session(session, HarnessCodexCLI)
			r.Harness.TurnID = turn
		}

	case HarnessOpenCode:
		for _, key := range []string{"X-Session-Id", "Session-Id", "X-Session-Affinity"} {
			if s, ok := single(h, key, c); ok {
				if openCodeSID.MatchString(s) {
					c.session(s, HarnessOpenCode)
				} else {
					c.invalid(strings.ToLower(key), "format")
				}
			}
		}
	}

	for _, key := range x.extraHeaders {
		if v, ok := single(h, key, c); ok {
			if s, ok := boundedASCII(v, maxSessionID); ok {
				c.session(s, "header:"+strings.ToLower(key))
			} else {
				c.invalid(strings.ToLower(key), "format")
			}
		}
	}
}

// detect names the request's harness when its extractor is enabled, and
// records it with its version. A version that is not verified is counted and
// ignored.
func (x *Extractor) detect(h http.Header, c *collector) string {
	a := agentident.Detect(h)
	name := harnessNames[a.Type]
	if name == "" || !x.harness[name] {
		return ""
	}
	if !a.SignalsVerified {
		c.invalid(name, "unverified_version")
		return ""
	}
	c.r.Harness.Name, c.r.Harness.Version = name, a.Version
	return name
}

// claudeMetadataSession reads the session_id inside Claude Code's
// metadata.user_id, a JSON-encoded string
// {"device_id":...,"account_uuid":...,"session_id":"<uuid>"}. Only
// session_id is read; the other members are never kept.
func claudeMetadataSession(body []byte, keys int, c *collector) string {
	if keys&keyUserID == 0 {
		return ""
	}
	var b struct {
		Metadata struct {
			UserID json.RawMessage `json:"user_id"`
		} `json:"metadata"`
	}
	if json.Unmarshal(body, &b) != nil {
		return ""
	}
	inner, ok := jsonString(b.Metadata.UserID)
	if !ok || !strings.HasPrefix(strings.TrimSpace(inner), "{") {
		return "" // another shape (e.g. the legacy user_..._session_...): unverified, ignored
	}
	var u struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal([]byte(inner), &u) != nil || !uuidRe.MatchString(u.SessionID) {
		c.invalid("claude_code.metadata.user_id", "format")
		return ""
	}
	return strings.ToLower(u.SessionID)
}

// codexTurnMetadata reads session_id and turn_id from Codex's
// X-Codex-Turn-Metadata JSON. Nothing else in it is kept (installation_id
// is a per-install identifier).
func codexTurnMetadata(raw string) (session, turn string, ok bool) {
	if len(raw) > maxTurnMetadata {
		return "", "", false
	}
	var m struct {
		SessionID string `json:"session_id"`
		TurnID    string `json:"turn_id"`
	}
	if json.Unmarshal([]byte(raw), &m) != nil {
		return "", "", false
	}
	if m.SessionID != "" && !uuidRe.MatchString(m.SessionID) || m.TurnID != "" && !uuidRe.MatchString(m.TurnID) {
		return "", "", false
	}
	return strings.ToLower(m.SessionID), strings.ToLower(m.TurnID), true
}
