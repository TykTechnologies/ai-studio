package hook

import (
	"encoding/json"
	"io"
	"strings"
	"unicode"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// The exit codes of a hook. All clients deny a call on ExitDeny. On ExitFailed
// they do so only if the hook is set up to block when it fails.
const (
	ExitOK     = 0
	ExitFailed = 1
	ExitDeny   = 2
)

// Answer tells the client the result of Check, and returns the exit code.
func Answer(agent string, r Result, stdout, stderr io.Writer) int {
	outcome, reason := r.Outcome, oneLine(r.Reason)
	switch {
	case r.Err != nil:
		_, _ = io.WriteString(stderr, "tyk-ai: "+oneLine(r.Err.Error())+"\n")
		return ExitFailed
	case outcome == "" && r.FailClosed && agent == GrokBuild && r.Event.form != terminal && !r.Event.SessionStart:
		// The app's documentation says that it blocks a call if a hook that must
		// not fail prints nothing. An allow could keep the app from asking the
		// user, so no other hook gives one for a call without a decision. A deny
		// or an ask of another hook still counts.
		_ = json.NewEncoder(stdout).Encode(answer(r.Event.form, toolrule.Allow, ""))
		return ExitOK
	case outcome == "":
		return ExitOK
	case outcome == toolrule.Ask && (agent == Codex || r.Event.form == desktopTool):
		// They would run the call.
		outcome = toolrule.Deny
		reason = strings.TrimSpace("This call needs a confirmation, which this agent cannot ask for. " + reason)
	}
	switch {
	case reason != "" || outcome == toolrule.Allow:
	case outcome == toolrule.Ask:
		reason = "The policy asks for a confirmation of this call."
	default:
		reason = "The policy does not allow this call."
	}
	if r.Decision != nil && r.Decision.RuleID != "" && r.Decision.RuleID != MCPRule && outcome != toolrule.Allow {
		reason += " (rule " + r.Decision.RuleID + ")"
	}
	if r.Unread {
		_, _ = io.WriteString(stderr, reason+"\n")
		return ExitDeny
	}
	if err := json.NewEncoder(stdout).Encode(answer(r.Event.form, outcome, reason)); err != nil && outcome != toolrule.Allow {
		_, _ = io.WriteString(stderr, reason+"\n")
		return ExitDeny
	}
	return ExitOK
}

func answer(f form, outcome toolrule.Outcome, reason string) any {
	if f != terminal {
		return struct {
			Permission   toolrule.Outcome `json:"permission"`
			UserMessage  string           `json:"user_message,omitempty"`
			AgentMessage string           `json:"agent_message,omitempty"`
		}{outcome, reason, reason}
	}
	type specific struct {
		Event    string           `json:"hookEventName"`
		Decision toolrule.Outcome `json:"permissionDecision"`
		Reason   string           `json:"permissionDecisionReason,omitempty"`
	}
	return struct {
		Specific specific `json:"hookSpecificOutput"`
	}{specific{"PreToolUse", outcome, reason}}
}

// Greet shows the user a message at the start of a session.
func Greet(e Event, message string, stdout, stderr io.Writer) {
	if e.form != terminal {
		_, _ = io.WriteString(stderr, message+"\n") // it has no answer for the user
		return
	}
	_ = json.NewEncoder(stdout).Encode(struct {
		Message string `json:"systemMessage"`
	}{message})
}

func oneLine(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, s))
}
