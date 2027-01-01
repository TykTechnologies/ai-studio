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
	outcome, reason, f := r.Outcome, oneLine(r.Reason), r.Event.form
	detail := "" // for the user only, since it can name a file of this machine
	// Only the command in the desktop app's settings has the flag, which so also
	// says the form of the answer if the event does not.
	denies := r.FailClosed && agent == GrokBuild && !r.Event.SessionStart && (r.Err != nil || r.Unread || r.Event.unknown)
	switch {
	case denies:
		outcome, f = toolrule.Deny, desktop
		if r.Err != nil {
			reason, detail = unchecked, " ("+oneLine(r.Err.Error())+")"
		} else if r.Event.unknown {
			reason = unchecked
		}
	case r.Err != nil:
		_, _ = io.WriteString(stderr, "tyk-ai: "+oneLine(r.Err.Error())+"\n")
		return ExitFailed
	case outcome == "":
		return ExitOK // only a rule allows a call
	case outcome == toolrule.Allow && agent == Codex:
		// It takes this answer for a failed hook, and then blocks the call if the
		// hook is set up to. Without an answer the call goes on.
		return ExitOK
	case outcome == toolrule.Ask && (agent == Codex || f == desktopTool):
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
	if r.Unread && !denies {
		_, _ = io.WriteString(stderr, reason+"\n")
		return ExitDeny
	}
	if err := json.NewEncoder(stdout).Encode(answer(f, outcome, reason, detail)); err != nil && outcome != toolrule.Allow {
		_, _ = io.WriteString(stderr, reason+detail+"\n")
		return ExitDeny
	}
	return ExitOK
}

func answer(f form, outcome toolrule.Outcome, reason, detail string) any {
	if f != terminal {
		return struct {
			Permission   toolrule.Outcome `json:"permission"`
			UserMessage  string           `json:"user_message,omitempty"`
			AgentMessage string           `json:"agent_message,omitempty"`
		}{outcome, reason + detail, reason}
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
