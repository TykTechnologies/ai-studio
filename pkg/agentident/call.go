package agentident

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// RequestClass values, as in models.RequestClass.
const (
	ClassMain       = "main"
	ClassSubagent   = "subagent"
	ClassCompaction = "compaction"
	ClassAuxiliary  = "auxiliary"
)

// Autonomy values, as in models.Autonomy.
const (
	AutonomyInteractive = "interactive"
	AutonomySupervised  = "supervised" // no agent says so yet
	// AutonomyAutonomous means only that the harness says it runs headless.
	// A person may still have started it.
	AutonomyAutonomous = "autonomous"
	AutonomyUnknown    = "unknown"
)

// maxTurnMetadata bounds the Codex turn-metadata header we parse.
const maxTurnMetadata = 4096

// Call is where one request belongs in its agent's session, as the harness
// says itself. A field the harness does not send is empty; nothing is
// guessed. Like everything in this package it is untrusted: it never grants or
// raises a limit; may stop a session earlier (models.SessionCap).
type Call struct {
	Agent string `json:"agent"` // agent type id
	// SessionID is the harness's own session id (Agent.SessionID).
	SessionID string `json:"session_id,omitempty"`
	// TurnID is the user prompt the call belongs to. A sub-agent's calls
	// carry the turn of the prompt that led to it.
	TurnID string `json:"turn_id,omitempty"`
	// ParentSessionID is set only when the harness gives a sub-agent a
	// session of its own (OpenCode). Claude Code and Codex sub-agents share
	// the main session and are told apart by SubagentID.
	ParentSessionID string `json:"parent_session_id,omitempty"`
	// SubagentID is the sub-agent within the session, and ParentSubagentID
	// the sub-agent that started it, empty when the main thread did.
	SubagentID       string `json:"subagent_id,omitempty"`
	ParentSubagentID string `json:"parent_subagent_id,omitempty"`
	RequestClass     string `json:"request_class,omitempty"`
	Compaction       string `json:"compaction,omitempty"` // auto or manual, on a compaction call
	Autonomy         string `json:"autonomy,omitempty"`
	// Invalid lists the headers that were sent but could not be used.
	Invalid []string `json:"-"`
}

// Call reads the harness's session structure from h. It returns nil when the
// agent is not recognised or its version's headers are not verified.
func (a Agent) Call(h http.Header) *Call {
	if !a.SignalsVerified {
		return nil
	}
	c := &Call{Agent: a.Type, Autonomy: AutonomyUnknown}
	session, _ := a.Sessions(h, c.invalid)
	c.SessionID = session
	switch a.Type {
	case ClaudeCode:
		c.claudeCode(h, c.invalid)
	case Codex:
		c.codex(h, session)
	case OpenCode:
		c.openCode(h, session)
	}
	return c
}

// ClaudeCodeCall is what Claude Code says about a call besides its session. The
// version's headers must be verified (Agent.SignalsVerified). invalid is called
// as by Agent.Sessions.
func ClaudeCodeCall(h http.Header, invalid func(header, reason string)) Call {
	c := Call{Agent: ClaudeCode, Autonomy: AutonomyUnknown}
	c.claudeCode(h, invalid)
	return c
}

// claudeCode reads the gateway hint headers
// (CLAUDE_CODE_GATEWAY_HINT_HEADERS=1). Without them only the session id and
// a sub-agent's ids are sent, so there is no turn, and a call of the main
// thread has no class.
func (c *Call) claudeCode(h http.Header, invalid func(header, reason string)) {
	read := func(key string, parse func(string) string) string { return sessionHeader(h, key, parse, invalid) }
	c.TurnID = read("X-Claude-Code-Prompt-Id", uuid)
	c.SubagentID = read("X-Claude-Code-Agent-Id", claudeAgentID)
	c.ParentSubagentID = read("X-Claude-Code-Parent-Agent-Id", claudeAgentID)
	if c.SubagentID == "" || c.ParentSubagentID == c.SubagentID {
		c.ParentSubagentID = ""
	}
	c.Compaction = read("X-Claude-Code-Compaction", compactionTrigger)
	c.RequestClass = read("X-Claude-Code-Request-Class", requestClass)
	if c.RequestClass == "" {
		switch {
		case c.Compaction != "":
			c.RequestClass = ClassCompaction
		case c.SubagentID != "":
			c.RequestClass = ClassSubagent
		}
	}
	// claude-cli/2.1.355 (external, cli): the entry point is cli in the
	// terminal UI and sdk-cli with -p.
	_, comment, _ := strings.Cut(h.Get("User-Agent"), "(external, ")
	switch comment[:max(strings.IndexAny(comment, ",)"), 0)] {
	case "cli":
		c.Autonomy = AutonomyInteractive
	case "sdk-cli":
		c.Autonomy = AutonomyAutonomous
	}
}

// codex: session is the main thread's id, also on a sub-agent's calls, which
// carry their own Thread-Id.
func (c *Call) codex(h http.Header, session string) {
	thread := uuid(one(h, "Thread-Id")) // Sessions counts a malformed one
	parent := c.read(h, "X-Codex-Parent-Thread-Id", uuid)
	if session != "" && thread != session {
		c.SubagentID = thread
	}
	if c.SubagentID != "" && parent != session && parent != thread {
		c.ParentSubagentID = parent
	}
	// Only the members named here are read. The metadata also holds
	// workspace paths and an installation id, which must never be kept.
	var m struct {
		TurnID      string `json:"turn_id"`
		RootTurnID  string `json:"root_turn_id"`
		RequestKind string `json:"request_kind"`
		Compaction  struct {
			Trigger string `json:"trigger"`
		} `json:"compaction"`
	}
	const metadata = "x-codex-turn-metadata"
	// Empty is not sent, as for the other headers.
	if vs := h["X-Codex-Turn-Metadata"]; len(vs) > 1 || len(vs) == 1 && strings.TrimSpace(vs[0]) != "" {
		if len(vs) != 1 || len(vs[0]) > maxTurnMetadata || json.Unmarshal([]byte(vs[0]), &m) != nil {
			c.invalid(metadata, "format")
			m.TurnID, m.RootTurnID, m.RequestKind, m.Compaction.Trigger = "", "", "", ""
		}
	}
	// A sub-agent has turns of its own; the root turn is the user's prompt.
	turn := m.RootTurnID
	if turn == "" {
		turn = m.TurnID
	}
	if c.TurnID = uuid(turn); c.TurnID == "" && turn != "" {
		c.invalid(metadata, "format")
	}
	switch {
	case m.RequestKind == "compaction":
		c.RequestClass = ClassCompaction
		c.Compaction = compactionTrigger(m.Compaction.Trigger)
	case c.SubagentID != "":
		c.RequestClass = ClassSubagent
	case m.RequestKind == "turn":
		c.RequestClass = ClassMain
	}
	if h.Get("Originator") == "codex_exec" || strings.HasPrefix(h.Get("User-Agent"), "codex_exec/") {
		c.Autonomy = AutonomyAutonomous
	}
}

// openCode has no turn or compaction signal, and its title calls look like
// any other, so only a sub-agent's calls get a class.
func (c *Call) openCode(h http.Header, session string) {
	parent := c.read(h, "X-Opencode-Parent-Session-Id", openCodeSession)
	if parent != "" && parent != session {
		c.ParentSessionID = parent
		c.RequestClass = ClassSubagent
	}
}

// read is the value parse makes of the header, by the rules of the session
// headers.
func (c *Call) read(h http.Header, key string, parse func(string) string) string {
	return sessionHeader(h, key, parse, c.invalid)
}

func (c *Call) invalid(header, _ string) { c.Invalid = append(c.Invalid, header) }

func requestClass(v string) string {
	if KnownClass(v) {
		return v
	}
	return ""
}

// KnownClass reports whether v is one of the request classes above.
func KnownClass(v string) bool {
	switch v {
	case ClassMain, ClassSubagent, ClassCompaction, ClassAuxiliary:
		return true
	}
	return false
}

// KnownAutonomy reports whether v is one of the autonomy values above, other
// than AutonomyUnknown.
func KnownAutonomy(v string) bool {
	switch v {
	case AutonomyInteractive, AutonomySupervised, AutonomyAutonomous:
		return true
	}
	return false
}

func compactionTrigger(v string) string {
	if v == "auto" || v == "manual" {
		return v
	}
	return ""
}

func claudeAgentID(v string) string {
	if all(v, func(b byte) bool { return isAlnum(b) || b == '-' || b == '_' }) {
		return v
	}
	return ""
}

type callKey struct{}

// WithCall returns ctx carrying c.
func WithCall(ctx context.Context, c *Call) context.Context {
	return context.WithValue(ctx, callKey{}, c)
}

// CallFrom returns the request's Call, or nil when no agent was recognised.
func CallFrom(ctx context.Context) *Call {
	c, _ := ctx.Value(callKey{}).(*Call)
	return c
}
