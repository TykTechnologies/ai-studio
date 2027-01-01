package ledger

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolcall"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
)

// A rule about commands or files needs what the agent was asked to do, which only
// the captured content of agent tracing has. It is read for the calculation, with
// an audit record, and not kept: a result has the ids of calls and nothing else.
//
// What a call depended on beside its input is not recorded: the system, the working
// and the home folder, and where links lead. A path counts as written, which the
// result says, and a call for which one of the others makes a difference is not
// evaluable.

// ToolInputs reads captured inputs of tool calls (agenttracing.ToolInputReader).
type ToolInputs func(ctx context.Context, appID uint, spanIDs [][]byte, each func(spanID []byte, in agenttracing.ToolInput)) error

// ErrNoToolInputs: a rule needs captured content, and there is no way to read it.
var ErrNoToolInputs = errors.New("the captured input of tool calls cannot be read")

// ReadsContent reports whether levers need captured content, for which their user
// needs a permission.
func ReadsContent(levers []models.WhatIfLever) bool {
	return slices.ContainsFunc(levers, func(l models.WhatIfLever) bool {
		lever, err := leverOf(l.ID, l.Params)
		if err != nil {
			return false
		}
		t, ok := lever.(*toolRule)
		return ok && t.readsInput()
	})
}

const (
	// inputSpans is how many inputs are read at a time, with one check of the time limit.
	inputSpans = 200
	// inputSlack is how long after a call its answer can end, which is when the
	// tools that it asked for start.
	inputSlack = 15 * time.Minute
	clientTool = "inferred_client_tool" // models.AgentTraceSpan.Kind
)

// systems are those that a recorded call can be from.
var systems = []string{"linux", "darwin", "windows"}

func (t *toolRule) readsInput() bool { return t.kind != permission.MCP }

// hookOf is the agent of an agent type, as in package toolcall. It is "" for one
// that has no hook.
func hookOf(agentType string) string {
	agent := strings.ReplaceAll(agentType, "_", "-")
	if slices.Contains([]string{toolcall.ClaudeCode, toolcall.Codex, toolcall.GrokBuild}, agent) {
		return agent
	}
	return ""
}

// unknownAgent reports whether an agent type does not say which agent it is. It can be
// one that has a hook: a gateway does not recognise every agent by itself.
func unknownAgent(agentType string) bool {
	return agentType == models.AgentTypeGeneric || !slices.Contains(models.BuiltinAgentTypes, agentType)
}

// about says whether the rule, one that reads inputs, can be about a tool, and why
// it cannot be decided in any case.
func (t *toolRule) about(agentType, tool string) (about bool, unclear models.WhatIfReason) {
	if agent := hookOf(agentType); agent != "" {
		own := ownName(tool)
		switch {
		case toolcall.RunsTools(agent, own):
			return true, models.WhatIfCallsInside
		case toolcall.About(agent, own, t.kind):
			return true, ""
		case agent == toolcall.Codex && t.kind == permission.Shell:
			c, _ := contextledger.Rule(contextledger.PartInput, contextledger.Block{Kind: contextledger.KindToolResult}, tool)
			return c == contextledger.CategoryShell, models.WhatIfNoHook
		}
		return false, ""
	}
	if contextledger.MCPServer(tool) != "" {
		return false, ""
	}
	if unknownAgent(agentType) {
		return true, models.WhatIfAgentUnknown
	}
	return true, models.WhatIfNoHook // what the tools of other agents do is not known
}

// judgeInput is what the hook would have said about a call with that input.
func (t *toolRule) judgeInput(agentType, tool string, in agenttracing.ToolInput) judgement {
	unclear := func(why models.WhatIfReason) judgement {
		return judgement{about: true, verdict: ruleUnclear, reason: why}
	}
	switch {
	case in.Truncated:
		return unclear(models.WhatIfInputTruncated)
	case in.Redacted:
		return unclear(models.WhatIfInputRedacted)
	}
	asked, ok := toolcall.Asked(hookOf(agentType), ownName(tool), in.Content)
	if !ok {
		return unclear(models.WhatIfHookUndecided)
	}
	// Several systems, as the client did not say its own.
	var all []judgement
	for _, os := range systems {
		what := asked.Read(toolrule.Call{OS: os})
		if os != "windows" && slices.ContainsFunc(what.Calls, func(c toolrule.Call) bool { return onlyWindows(c.Path) }) {
			continue
		}
		all = append(all, t.effect(what))
	}
	for _, j := range all[1:] {
		if j != all[0] {
			return unclear(models.WhatIfPlaceUnknown)
		}
	}
	return all[0]
}

// onlyWindows: C:\x and \\server\x. Agents write paths of other systems with /.
func onlyWindows(path string) bool {
	return strings.HasPrefix(path, `\\`) || len(path) > 2 && path[1] == ':' && (path[2] == '\\' || path[2] == '/')
}

func (t *toolRule) effect(what toolcall.Effect) judgement {
	out := judgement{about: true}
	if what.Kind == "" { // it does nothing that a rule can be about
		return out
	}
	unclear := func(why models.WhatIfReason) {
		if out.verdict == ruleSilent || why != models.WhatIfHookUndecided {
			out.verdict, out.reason = ruleUnclear, why
		}
	}
	if what.Gap != "" {
		unclear(models.WhatIfHookUndecided)
	}
	for _, c := range what.Calls {
		d := t.set.Evaluate(c)
		switch {
		case d.Outcome == t.Outcome: // all that a call does has to be allowed
			return judgement{about: true, verdict: ruleMatches}
		case d.Gap == toolrule.NotEvaluable:
			unclear(models.WhatIfPlaceUnknown)
		case d.Gap != "":
			unclear(models.WhatIfHookUndecided)
		case what.Folder:
			unclear(models.WhatIfPlaceUnknown) // it can be a file or a folder
		}
	}
	return out
}

// askedTool is a tool call that a model asked for.
type askedTool struct {
	name string
	ref  string // LedgerBlock.ToolRef, "" for none
	// Of the call and its chat record.
	call  *models.LedgerCall
	agent string // type
	span  []byte // of the model call in agent tracing, empty for none

	verdicts map[*ruleRun]judgement // of the rules that read its input
}

// inputKey finds the span of a tool call. An id (ref) alone does not say it: a client can
// send one again, in another session or for another tool.
type inputKey struct {
	app  uint
	key  int32
	ref  string
	call string // the span of the model call that asked for it
	tool string
}

// judgeInputs fills in the verdicts of tools. No input is kept.
func (c *ruleScan) judgeInputs(tools []*askedTool) error {
	wanted := map[inputKey][]*askedTool{}
	apps := map[uint][]*askedTool{}
	for _, tool := range tools {
		for _, rule := range c.rules {
			if !rule.readsInput() {
				continue
			}
			about, why := rule.about(tool.agent, tool.name)
			j := judgement{about: about}
			if about {
				j.verdict, j.reason = ruleUnclear, why
				if why == "" {
					j.reason = models.WhatIfInputNotCaptured // until it is found
				}
			}
			if tool.verdicts == nil {
				tool.verdicts = map[*ruleRun]judgement{}
			}
			tool.verdicts[rule] = j
		}
		if tool.ref == "" || len(tool.span) == 0 || !tool.needsInput() {
			continue
		}
		k := inputKey{tool.call.AppID, tool.call.KeyID, tool.ref, string(tool.span), ownName(tool.name)}
		wanted[k] = append(wanted[k], tool)
		apps[tool.call.AppID] = append(apps[tool.call.AppID], tool)
	}
	for app, some := range apps {
		if err := c.judgeApp(app, some, wanted); err != nil {
			return err
		}
	}
	return nil
}

func (t *askedTool) needsInput() bool {
	for _, j := range t.verdicts {
		if j.reason == models.WhatIfInputNotCaptured {
			return true
		}
	}
	return false
}

// spansOf are the spans of tools, and of what else the same model calls asked for.
func (c *ruleScan) spansOf(app uint, tools []*askedTool) (out []models.AgentTraceSpan, err error) {
	byTime := slices.SortedFunc(slices.Values(tools), func(a, b *askedTool) int { return a.call.CalledAt.Compare(b.call.CalledAt) })
	for some := range slices.Chunk(byTime, 500) {
		calls := map[string]bool{}
		for _, tool := range some {
			calls[string(tool.span)] = true
		}
		parents := make([][]byte, 0, len(calls))
		for span := range calls {
			parents = append(parents, []byte(span))
		}
		var rows []models.AgentTraceSpan
		// No index has the parent. The one by App, kind and time leaves few to look at.
		if err := c.db.Select("span_id", "session_id", "parent_span_id", "tool_name", "tool_call_ids").
			Where("app_id = ? AND kind = ? AND start_time >= ? AND start_time <= ? AND parent_span_id IN ?", app, clientTool,
				some[0].call.CalledAt, some[len(some)-1].call.CalledAt.Add(inputSlack), parents).
			Order("start_time, span_id").Limit(maxRuleBlocks).Find(&rows).Error; err != nil {
			return nil, err
		}
		if len(rows) == maxRuleBlocks {
			return nil, errRowLimit
		}
		out = append(out, rows...)
	}
	return out, nil
}

func (c *ruleScan) judgeApp(app uint, asked []*askedTool, wanted map[inputKey][]*askedTool) error {
	rows, err := c.spansOf(app, asked)
	if err != nil {
		return err
	}
	of := map[string][]*askedTool{} // by span
	var spans []*models.AgentTraceSpan
	for i := range rows {
		for _, id := range rows[i].ToolCallIDs {
			for key, k := range c.keys {
				ref := k.ToolRef(id)
				at := inputKey{app, key, string(ref[:]), string(rows[i].ParentSpanID), ownName(rows[i].ToolName)}
				tools, ok := wanted[at]
				if !ok {
					continue
				}
				delete(wanted, at) // the first span counts
				if of[string(rows[i].SpanID)] == nil {
					spans = append(spans, &rows[i])
				}
				of[string(rows[i].SpanID)] = append(of[string(rows[i].SpanID)], tools...)
			}
		}
	}
	// By session: each read has an audit record for each of its sessions.
	slices.SortFunc(spans, func(a, b *models.AgentTraceSpan) int {
		return cmp.Or(cmp.Compare(a.SessionID, b.SessionID), slices.Compare(a.SpanID, b.SpanID))
	})
	for some := range slices.Chunk(spans, inputSpans) {
		ids := make([][]byte, len(some))
		for i, s := range some {
			ids[i] = s.SpanID
		}
		if err := c.inputs(c.ctx, app, ids, func(id []byte, in agenttracing.ToolInput) {
			for _, tool := range of[string(id)] {
				for rule, j := range tool.verdicts {
					if j.reason == models.WhatIfInputNotCaptured {
						tool.verdicts[rule] = rule.judgeInput(tool.agent, tool.name, in)
					}
				}
			}
		}); err != nil {
			return err
		}
	}
	return nil
}
