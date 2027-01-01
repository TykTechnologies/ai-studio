package ledger

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolcall"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// captured are the inputs that agent tracing has, by span.
type captured struct {
	t      *testing.T
	db     *gorm.DB
	inputs map[string]agenttracing.ToolInput
	read   map[uint][]string // spans, by App
	err    error
}

// add stores the span of a tool call with an id of asksFor, which the answer to a
// request asked for, and its input if there is one.
func (c *captured) add(app uint, request, callID string, at time.Time, in *agenttracing.ToolInput) {
	c.t.Helper()
	id := fmt.Appendf(nil, "%08d", len(c.inputs)+1)
	parent, err := hex.DecodeString(traceSpan(request))
	require.NoError(c.t, err)
	require.NoError(c.t, c.db.Create(&models.AgentTraceSpan{AppID: app, SpanID: id, ParentSpanID: parent, TraceID: []byte("trace"), SessionID: "s", Kind: clientTool, Name: "x", ToolName: strings.TrimLeft(callID, "t0123456789"),
		StartTime: at, Status: "ok", ContentState: "full", ToolCallIDs: []string{callID}}).Error)
	if in == nil {
		in = &agenttracing.ToolInput{}
	}
	c.inputs[string(id)] = *in
}

func (c *captured) open(_ context.Context, app uint, ids [][]byte, each func([]byte, agenttracing.ToolInput)) error {
	if c.err != nil {
		return c.err
	}
	for _, id := range ids {
		c.read[app] = append(c.read[app], string(id))
		if in := c.inputs[string(id)]; in.Content != nil {
			each(id, in)
		}
	}
	return nil
}

func (c *captured) whatIf(scope models.WhatIfScope, rules ...string) (out []models.WhatIfMatches) {
	c.t.Helper()
	run := models.WhatIfResult{Scope: scope}
	for _, rule := range rules {
		run.Levers = append(run.Levers, toolRuleOf(rule))
	}
	require.NoError(c.t, RunWhatIf(c.t.Context(), c.db, &run, c.open))
	for _, l := range run.Levers {
		require.NotNil(c.t, l.Matches, "%v", l.Params)
		out = append(out, *l.Matches)
	}
	return out
}

func input(text string) *agenttracing.ToolInput {
	return &agenttracing.ToolInput{Content: []byte(text)}
}

func TestWhatIfInput_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(models.AgentTraceModels()...))
		h := newHub(t, db)
		noNetwork(t)
		secrets.SetEncryptionKey("a key for tests of this package!")
		sealed, err := secrets.EncryptValue(base64.StdEncoding.EncodeToString(testSecret))
		require.NoError(t, err)
		require.NoError(t, db.Create(&models.LedgerKey{ID: 1, SecretEncrypted: sealed}).Error)
		c := &captured{t: t, db: db, inputs: map[string]agenttracing.ToolInput{}, read: map[uint][]string{}}
		agent := func(id string) func(*models.LLMChatRecord) {
			return func(r *models.LLMChatRecord) { r.AgentTypeID = id }
		}
		at := today().Add(time.Hour)
		a := h.session("a")
		a.at = at
		// The ids are t0Bash, t1Bash and so on.
		a.call(user("go"), asksFor("Bash", "Bash", "Bash", "Bash", "Bash", "Bash", "Read", "mcp__jira__search", "WebSearch"))
		b := h.session("b") // the same ids, in another session later
		b.at = at.Add(time.Hour)
		b.call(user("go"), asksFor("Bash", "Read", "Write"))
		other := h.session("o")
		other.at = at.Add(2 * time.Hour)
		other.call(user("go"), asksFor("bash", "jira__search"))
		for g, id := range map[*gateway]string{a: "claude_code", b: "claude_code", other: "opencode"} {
			rows := named(g)
			for i := range rows.records {
				agent(id)(&rows.records[i])
			}
			h.put(rows)
		}
		end := a.at.Add(time.Second)
		c.add(1, "a-req-1", "t0Bash", end, input(`{"command":"git push --force origin main"}`))
		c.add(1, "a-req-1", "t1Bash", end, input(`{"command":"ls && git status"}`))
		c.add(1, "a-req-1", "t2Bash", end, &agenttracing.ToolInput{Content: []byte(`{"command":"git push --force`), Truncated: true})
		c.add(1, "a-req-1", "t3Bash", end, &agenttracing.ToolInput{Content: []byte(`{"command":"git push --force [REDACTED:SECRET]"}`), Redacted: true})
		c.add(1, "a-req-1", "t4Bash", end, input(`{"command":"$CMD --force"}`))
		c.add(1, "a-req-1", "t5Bash", end, nil) // not captured
		c.add(1, "a-req-1", "t6Read", end, input(`{"file_path":"/home/dev/.env"}`))
		c.add(2, "a-req-1", "t5Bash", end, input(`{"command":"git push --force"}`)) // another App's
		c.add(1, "b-req-1", "t1Read", b.at.Add(time.Second), input(`{"file_path":"src/a.go"}`))
		h.work()

		got := c.whatIf(theDay(), "shell:git push --force*", "read:**/.env", "read:/etc/**", "write:/etc/**", "mcp:jira/*")
		shell := got[0]
		call := func(request, tool string) string { return fmt.Sprint(h.recordID(request), " ", tool) }
		ids := map[string]uint{}
		for _, s := range []string{"a", "b", "o"} {
			rollup, _ := h.stored(s)
			ids[s] = rollup.ID
		}
		assert.Equal(t, map[uint][]string{
			ids["a"]: {call("a-req-1", "Bash"), call("a-req-1", "Bash?"), call("a-req-1", "Bash?"), call("a-req-1", "Bash?"), call("a-req-1", "Bash?")},
			ids["b"]: {call("b-req-1", "Bash?")}, // the span of a's call is from before
			ids["o"]: {call("o-req-1", "bash?")},
		}, matched(&shell))
		assert.Equal(t, []int64{3, 3, 8, 1, 6}, []int64{shell.Calls, shell.CheckedCalls, shell.ToolCalls, shell.Matched, shell.NotEvaluable})
		assert.Equal(t, []models.WhatIfUnclear{{Reason: models.WhatIfInputNotCaptured, Calls: 2}, {Reason: models.WhatIfHookUndecided, Calls: 1},
			{Reason: models.WhatIfInputRedacted, Calls: 1}, {Reason: models.WhatIfInputTruncated, Calls: 1}, {Reason: models.WhatIfNoHook, Calls: 1}}, shell.Reasons)

		assert.Equal(t, []int64{3, 1, 2}, []int64{got[1].ToolCalls, got[1].Matched, got[1].NotEvaluable})
		assert.Equal(t, []models.WhatIfUnclear{{Reason: models.WhatIfNoHook, Calls: 1}, {Reason: models.WhatIfPlaceUnknown, Calls: 1}}, got[1].Reasons, "a relative path")
		assert.Equal(t, []int64{3, 0, 2}, []int64{got[2].ToolCalls, got[2].Matched, got[2].NotEvaluable})
		assert.Equal(t, []int64{2, 0, 2}, []int64{got[3].ToolCalls, got[3].Matched, got[3].NotEvaluable}, "without input it is not 0 blocked")
		assert.Equal(t, []int64{2, 1, 1}, []int64{got[4].ToolCalls, got[4].Matched, got[4].NotEvaluable})
		assert.Equal(t, []models.WhatIfUnclear{{Reason: models.WhatIfNoHook, Calls: 1}}, got[4].Reasons)
		assert.Empty(t, c.read[2], "only the spans of the calls")

		// Nothing that a call said is in the result.
		c.read = map[uint][]string{}
		run := models.WhatIfResult{Scope: models.WhatIfScope{SessionRollupIDs: []uint{ids["a"]}}, Levers: []models.WhatIfLever{toolRuleOf("shell:git *"), toolRuleOf("mcp:jira/*")}}
		require.NoError(t, RunWhatIf(t.Context(), db, &run, c.open))
		assert.Equal(t, []contextledger.Level{contextledger.LevelPayload, contextledger.LevelLedger}, []contextledger.Level{run.Levers[0].Level, run.Levers[1].Level})
		assert.Equal(t, int64(2), run.Levers[0].Matches.Matched)
		require.NoError(t, db.Create(&run).Error)
		var stored struct{ Levers string }
		require.NoError(t, db.Table("whatif_results").Select("levers").Where("id = ?", run.ID).Scan(&stored).Error)
		assert.NotContains(t, stored.Levers, "origin main")
		assert.NotContains(t, stored.Levers, "status")

		// MCP rules read no content, and the others are nothing without it.
		c.err = errors.New("no")
		assert.ErrorIs(t, RunWhatIf(t.Context(), db, &run, c.open), c.err)
		assert.ErrorIs(t, RunWhatIf(t.Context(), db, &run, nil), ErrNoToolInputs)
		c.whatIf(theDay(), "mcp:jira/*")
	})
}

func TestJudgeInput(t *testing.T) {
	const undecided, place = models.WhatIfHookUndecided, models.WhatIfPlaceUnknown
	for _, c := range []struct {
		agent, tool, input, rule string
		want                     ruleVerdict
		reason                   models.WhatIfReason
	}{
		{"claude_code", "Bash", `{"command":"ls"}`, "shell:git *", ruleSilent, ""},
		{"claude_code", "Bash", `{"command":"cd /x && git push"}`, "shell:git *", ruleMatches, ""},
		{"claude_code", "Bash", `{"command":"python3 -c 'x'"}`, "shell:git *", ruleUnclear, undecided},
		{"claude_code", "Bash", `{"command":7}`, "shell:git *", ruleUnclear, undecided},
		{"claude_code", "Bash", `{`, "shell:git *", ruleUnclear, undecided},
		{"claude_code", "Read", `{"file_path":"C:\\a\\.env"}`, "read:**/.env", ruleMatches, ""},
		{"claude_code", "Read", `{"file_path":"/home/d/.ssh/id"}`, "read:~/.ssh/**", ruleUnclear, place},
		{"claude_code", "Read", `{"file_path":"/repo/src/a"}`, "read:src/*", ruleUnclear, place},
		{"claude_code", "Read", `{"file_path":"/repo/.ENV"}`, "read:**/.env", ruleUnclear, place}, // the case counts only on some systems
		{"claude_code", "Grep", `{"pattern":"x","path":"/repo"}`, "read:**/.env", ruleUnclear, place},
		{"claude_code", "Grep", `{"pattern":"x","path":"/repo/.env"}`, "read:**/.env", ruleMatches, ""},
		{"codex", "exec_command", `{"cmd":"git push"}`, "shell:git *", ruleMatches, ""},
		{"codex", "exec_command", `{"cmd":"git status"}`, "shell:rm *", ruleSilent, ""},
		{"codex", "functions/exec_command", `{"cmd":"git push"}`, "shell:git *", ruleMatches, ""},
		{"codex", "apply_patch", `"*** Begin Patch\n*** Add File: /a/x\n*** Update File: /a/.env\n*** End Patch"`, "write:**/.env", ruleMatches, ""},
		{"codex", "apply_patch", `"*** Begin Patch\n*** Add File: /a/x\n*** End Patch"`, "write:**/.env", ruleSilent, ""},
		{"grok_build", "run_terminal_command", `{"command":"git push"}`, "shell:git *", ruleMatches, ""},
	} {
		l, err := leverOf(LeverToolRule, toolRuleOf(c.rule).Params)
		require.NoError(t, err)
		rule := l.(*toolRule)
		about, why := rule.about(c.agent, c.tool)
		assert.True(t, about && why == "", c.tool)
		assert.Equal(t, judgement{about: true, verdict: c.want, reason: c.reason}, rule.judgeInput(c.agent, c.tool, *input(c.input)), "%s on %s %s", c.rule, c.tool, c.input)
	}
}

// claude are the rows of a gateway's calls, as those of Claude Code.
func claude(g *gateway) sessionRows {
	rows := named(g)
	for i := range rows.records {
		rows.records[i].AgentTypeID = "claude_code"
	}
	return rows
}

// oneCall has the session a of Claude Code, whose model asked for tool at a time.
func oneCall(t *testing.T, tool string) (*hub, *captured, time.Time) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, db.AutoMigrate(models.AgentTraceModels()...))
	h := newHub(t, db)
	secrets.SetEncryptionKey("a key for tests of this package!")
	sealed, err := secrets.EncryptValue(base64.StdEncoding.EncodeToString(testSecret))
	require.NoError(t, err)
	require.NoError(t, db.Create(&models.LedgerKey{ID: 1, SecretEncrypted: sealed}).Error)
	g := h.session("a")
	g.at = today().Add(time.Hour + 5*time.Minute)
	at := g.at
	g.call(user("go"), asksFor(tool))
	h.put(claude(g))
	return h, &captured{t: t, db: db, inputs: map[string]agenttracing.ToolInput{}, read: map[uint][]string{}}, at
}

func TestAbout(t *testing.T) {
	for _, c := range []struct {
		agent, tool, rule string
		want              bool
		why               models.WhatIfReason
	}{
		{"codex", "exec", "shell:git *", true, models.WhatIfCallsInside},
		{"codex", "functions/exec", "read:**/.env", true, models.WhatIfCallsInside},
		{"codex", "exec", "write:/etc/**", true, models.WhatIfCallsInside},
		{"codex", "code_interpreter_call", "shell:git *", true, models.WhatIfNoHook}, // run by the vendor
		{"codex", "code_interpreter_call", "read:**/.env", false, ""},
		{"codex", "update_plan", "shell:git *", false, ""},
		{"claude_code", "exec", "shell:git *", false, ""},
		{"opencode", "bash", "shell:git *", true, models.WhatIfNoHook},
		{"", "run_terminal_command", "shell:git *", true, models.WhatIfAgentUnknown},
		{"generic", "exec", "read:**/.env", true, models.WhatIfAgentUnknown},
	} {
		l, err := leverOf(LeverToolRule, toolRuleOf(c.rule).Params)
		require.NoError(t, err)
		about, why := l.(*toolRule).about(c.agent, c.tool)
		assert.Equal(t, c.want, about, "%s on %s", c.rule, c.tool)
		if about {
			assert.Equal(t, c.why, why, "%s on %s", c.rule, c.tool)
		}
	}
}

// A client can send the id of a call again. The input of one call never decides
// about another.
func TestWhatIfInput_ReusedID(t *testing.T) {
	const push, list = `{"command":"git push"}`, `{"command":"ls"}`
	// A second session of the App asks for the same tool with the same id, minutes later.
	two := func(t *testing.T) (*hub, *captured, time.Time) {
		h, in, at := oneCall(t, "Bash")
		g := h.session("b")
		g.at = at.Add(3 * time.Minute)
		g.call(user("go"), asksFor("Bash"))
		h.put(claude(g))
		h.work()
		return h, in, at
	}
	matches := func(h *hub, in *captured, session string) []int64 {
		rollup, _ := h.stored(session)
		m := in.whatIf(models.WhatIfScope{SessionRollupIDs: []uint{rollup.ID}}, "shell:git push")[0]
		return []int64{m.ToolCalls, m.Matched, m.NotEvaluable}
	}
	t.Run("each its own", func(t *testing.T) {
		h, in, at := two(t)
		in.add(1, "a-req-1", "t0Bash", at.Add(6*time.Minute), input(push)) // later than the other's
		in.add(1, "b-req-1", "t0Bash", at.Add(5*time.Minute), input(list))
		assert.Equal(t, []int64{1, 1, 0}, matches(h, in, "a"))
		assert.Equal(t, []int64{1, 0, 0}, matches(h, in, "b"))
		m := in.whatIf(theDay(), "shell:git push")[0]
		assert.Equal(t, []int64{2, 1, 0}, []int64{m.ToolCalls, m.Matched, m.NotEvaluable})
	})
	t.Run("only the other's", func(t *testing.T) {
		h, in, at := two(t)
		in.add(1, "b-req-1", "t0Bash", at.Add(5*time.Minute), input(push))
		assert.Equal(t, []int64{1, 0, 1}, matches(h, in, "a"))
		assert.Empty(t, in.read[1], "the other's input is not read")
		assert.Equal(t, []int64{1, 1, 0}, matches(h, in, "b"))
	})
	t.Run("a call or a span without the link", func(t *testing.T) {
		h, in, at := two(t)
		in.add(1, "a-req-1", "t0Bash", at.Add(2*time.Minute), input(push))
		in.add(1, "b-req-1", "t0Bash", at.Add(5*time.Minute), input(push))
		require.NoError(t, h.db.Model(&models.LLMChatRecord{}).Where("request_id = ?", "a-req-1").Update("trace_span_id", "").Error)
		require.NoError(t, h.db.Model(&models.AgentTraceSpan{}).Where("1 = 1").Update("parent_span_id", nil).Error)
		m := in.whatIf(theDay(), "shell:git push")[0]
		assert.Equal(t, []int64{2, 0, 2}, []int64{m.ToolCalls, m.Matched, m.NotEvaluable})
		assert.Empty(t, in.read[1])
	})
	t.Run("many calls with one id", func(t *testing.T) {
		const calls = 30
		h, in, at := oneCall(t, "Bash")
		g := h.session("b")
		g.at = at.Add(3 * time.Minute)
		for range calls {
			g.call(user("go"), asksFor("Bash"))
		}
		h.put(claude(g))
		h.work()
		for i := range calls { // the spans come in another order than the calls
			text := list
			if i%3 == 0 {
				text = push
			}
			in.add(1, fmt.Sprint("b-req-", i+1), "t0Bash", at.Add(4*time.Minute+time.Duration(calls-i)*time.Second), input(text))
		}
		in.add(1, "b-req-1", "t0Bash", at.Add(8*time.Minute), input(list)) // a later one of the first call does not count
		assert.Equal(t, []int64{calls, calls / 3, 0}, matches(h, in, "b"))
		assert.Len(t, in.read[1], calls)
	})
	t.Run("of another tool", func(t *testing.T) {
		h, c, at := oneCall(t, "Bash")
		h.work()
		c.add(1, "a-req-1", "t0Bash", at.Add(time.Minute), input(push))
		require.NoError(t, h.db.Model(&models.AgentTraceSpan{}).Where("1 = 1").Update("tool_name", "Monitor").Error)
		m := c.whatIf(theDay(), "shell:git push")[0]
		assert.Equal(t, []models.WhatIfUnclear{{Reason: models.WhatIfInputNotCaptured, Calls: 1}}, m.Reasons)
		assert.Empty(t, c.read[1])
	})
}

// A client that always sends the same id must not keep the only worker busy: the time
// limit counts between the windows, not in one. So this takes as long as with other ids.
func TestJudgeInputs_OneIDInManyCalls(t *testing.T) {
	const calls = 30_000
	db := pgtest.OpenSQLite(t)
	require.NoError(t, db.AutoMigrate(models.AgentTraceModels()...))
	key, err := contextledger.NewKey(1, testSecret)
	require.NoError(t, err)
	rule := &toolRule{Rule: "shell:git push", Outcome: toolrule.Deny}
	require.NoError(t, rule.prepare())
	c := &ruleScan{ctx: t.Context(), db: db, rules: []*ruleRun{{toolRule: rule}}, keys: map[int32]*contextledger.Key{1: key}}
	read := 0
	c.inputs = func(_ context.Context, _ uint, ids [][]byte, _ func([]byte, agenttracing.ToolInput)) error {
		read += len(ids)
		return nil
	}
	const same, others = 1, 2 // the Apps
	tools := map[uint][]*askedTool{}
	for app := uint(same); app <= others; app++ {
		call, spans := &models.LedgerCall{AppID: app, KeyID: 1, CalledAt: today()}, make([]models.AgentTraceSpan, calls)
		for i := range calls {
			id, span := "same", fmt.Appendf(nil, "%d%07d", app, i)
			if app == others {
				id = string(span)
			}
			ref := key.ToolRef(id)
			tools[app] = append(tools[app], &askedTool{name: "Bash", agent: "claude_code", ref: string(ref[:]), span: span, call: call})
			spans[i] = models.AgentTraceSpan{AppID: app, SpanID: span, ParentSpanID: span, TraceID: []byte("trace"), SessionID: "s", Kind: clientTool, Name: "x",
				ToolName: "Bash", StartTime: today().Add(time.Duration(calls-i) * time.Millisecond), Status: "ok", ContentState: "full", ToolCallIDs: []string{id}}
		}
		require.NoError(t, db.CreateInBatches(spans, 500).Error)
	}
	took := func(app uint) time.Duration {
		read = 0
		started := time.Now()
		require.NoError(t, c.judgeInputs(tools[app]))
		require.Equal(t, calls, read)
		return time.Since(started)
	}
	var one, other time.Duration
	for range 3 { // the computer may be busy with something else
		if other, one = took(others), took(same); one < 5*other {
			return
		}
	}
	assert.Fail(t, "one id takes longer", "%s, and %s with others", one, other)
}

// What else the App does is not read, so it cannot use up the limit.
func TestWhatIfInput_OtherSpans(t *testing.T) {
	h, c, at := oneCall(t, "Bash")
	old := maxRuleBlocks
	maxRuleBlocks = 5
	t.Cleanup(func() { maxRuleBlocks = old })
	for i := range 2 * maxRuleBlocks { // around it
		c.add(1, fmt.Sprint("other-", i), "t0Bash", at.Add(time.Duration(i+1)*time.Minute), input(`{"command":"git push"}`))
	}
	c.add(1, "a-req-1", "t0Bash", at.Add(5*time.Minute), input(`{"command":"git push"}`))
	h.work()
	for _, m := range c.whatIf(theDay(), "shell:git push", "mcp:jira/*") {
		assert.Empty(t, m.Incomplete)
		assert.Equal(t, []int64{1, 0}, []int64{m.CheckedCalls, m.NotEvaluable})
	}
	assert.Equal(t, int64(1), c.whatIf(theDay(), "shell:git push")[0].Matched)
	assert.Equal(t, []string{"00000011", "00000011"}, c.read[1])
}

// Each read writes an audit record for each of its sessions, so one has few sessions.
func TestJudgeInputs_BySession(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, db.AutoMigrate(models.AgentTraceModels()...))
	key, err := contextledger.NewKey(1, testSecret)
	require.NoError(t, err)
	rule := &toolRule{Rule: "shell:git push", Outcome: toolrule.Deny}
	require.NoError(t, rule.prepare())
	c := &ruleScan{ctx: t.Context(), db: db, rules: []*ruleRun{{toolRule: rule}}, keys: map[int32]*contextledger.Key{1: key}}
	const spans, sessions = 2 * inputSpans, 4
	session, audited, read := map[string]string{}, 0, 0
	c.inputs = func(_ context.Context, _ uint, ids [][]byte, _ func([]byte, agenttracing.ToolInput)) error {
		of := map[string]bool{}
		for _, id := range ids {
			of[session[string(id)]] = true
		}
		audited, read = audited+len(of), read+len(ids)
		return nil
	}
	var tools []*askedTool
	for i := range spans { // in turns
		id := fmt.Sprintf("%08d", i)
		ref := key.ToolRef(id)
		session[id] = fmt.Sprint("s", i%sessions)
		tools = append(tools, &askedTool{name: "Bash", agent: "claude_code", ref: string(ref[:]), span: []byte(id), call: &models.LedgerCall{AppID: 1, KeyID: 1, CalledAt: today()}})
		require.NoError(t, db.Create(&models.AgentTraceSpan{AppID: 1, SpanID: []byte(id), ParentSpanID: []byte(id), TraceID: []byte("trace"), SessionID: session[id], Kind: clientTool, Name: "x",
			ToolName: "Bash", StartTime: today(), Status: "ok", ContentState: "full", ToolCallIDs: []string{id}}).Error)
	}
	require.NoError(t, c.judgeInputs(tools))
	assert.Equal(t, []int{spans, sessions}, []int{read, audited})
}

// The runs of a user that may not read content any more, or whose reads cannot be
// audited, fail and say so.
func TestNextWhatIf_ToolInputs(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	newHub(t, db)
	require.NoError(t, db.Create(&models.User{ID: 2, Email: "a@example.com"}).Error)
	for _, c := range []struct {
		err  error
		want string
	}{
		{agenttracing.ErrForbidden, "may no longer read"}, {agenttracing.ErrAuditUnavailable, "audit trail"}, {agenttracing.ErrDisabled, "tracing is off"},
	} {
		run := models.WhatIfResult{Name: "x", CreatedBy: 2, Scope: theDay(), Levers: []models.WhatIfLever{toolRuleOf("shell:git *")}}
		require.NoError(t, AddWhatIf(db, &run))
		open := func(_ context.Context, r *models.WhatIfResult) (ToolInputs, error) {
			assert.Equal(t, uint(2), r.CreatedBy)
			return nil, c.err
		}
		require.NoError(t, nextWhatIf(t.Context(), db, open, time.Now()))
		require.NoError(t, db.First(&run, run.ID).Error)
		assert.Equal(t, models.WhatIfFailed, run.Status)
		assert.Contains(t, run.Error, c.want)
	}
}

func TestReadsContent(t *testing.T) {
	assert.False(t, ReadsContent([]models.WhatIfLever{toolRuleOf("mcp:jira/*"), truncateTo100}))
	assert.True(t, ReadsContent([]models.WhatIfLever{truncateTo100, toolRuleOf("write:/etc/**")}))
}

// For the recorded calls of the clients (testdata/agent_hooks), the rules say the
// same as in the hook, which knows the system and the working folder. Only a
// relative path is not evaluable here.
func TestJudgeInput_AsTheHook(t *testing.T) {
	rules := []string{"shell:echo ok*", "shell:git *", "read:**/notes.txt", "read:/probe/work/*", "read:/etc/**", "write:/probe/**", "write:/etc/**", "write:**/made.txt"}
	for agentType, dir := range map[string]string{"claude_code": "claude-code-", "codex": "codex-cli-", "grok_build": "grok-cli-"} {
		files, err := filepath.Glob("../../testdata/agent_hooks/" + dir + "*/linux-x64/payloads.jsonl")
		require.NoError(t, err)
		require.Len(t, files, 1)
		raw, err := os.ReadFile(files[0])
		require.NoError(t, err)
		same := 0
		for line := range bytes.Lines(raw) {
			var event struct {
				Payload struct {
					Event string          `json:"hook_event_name"`
					Tool  string          `json:"tool_name"`
					Cwd   string          `json:"cwd"`
					Input json.RawMessage `json:"tool_input"`
				}
			}
			require.NoError(t, json.Unmarshal(line, &event))
			p := event.Payload
			var fields toolcall.Fields
			if p.Event != "PreToolUse" || json.Unmarshal(p.Input, &fields) != nil {
				continue
			}
			agent := hookOf(agentType)
			hooked := toolcall.Call{Agent: agent, Name: p.Tool, Input: fields, Grok: agent == toolcall.GrokBuild}.Read(toolrule.Call{Cwd: p.Cwd, Home: "/home/dev", OS: "linux"})
			tool, sent := p.Tool, []byte(p.Input)
			if tool == "apply_patch" { // the model sends the patch alone
				sent = fields["command"]
			}
			if agent == toolcall.Codex && tool == "Bash" { // its name for the model
				tool, sent = "exec_command", bytes.Replace(sent, []byte(`"command"`), []byte(`"cmd"`), 1)
			}
			for _, pattern := range rules {
				l, err := leverOf(LeverToolRule, toolRuleOf(pattern).Params)
				require.NoError(t, err)
				rule := l.(*toolRule)
				if about, _ := rule.about(agentType, tool); !about {
					assert.NotEqual(t, rule.kind, hooked.Kind, "%s %s", agent, tool)
					continue
				}
				want, got := rule.effect(hooked), rule.judgeInput(agentType, tool, agenttracing.ToolInput{Content: sent})
				if got.reason == models.WhatIfPlaceUnknown {
					assert.True(t, hooked.Folder || !strings.HasPrefix(hooked.Calls[0].Path, "/"), "%s: %s %s", pattern, tool, sent)
					continue
				}
				assert.Equal(t, want, got, "%s: %s %s", pattern, tool, sent)
				same++
			}
		}
		assert.GreaterOrEqual(t, same, 5, agentType)
	}
}

// reading is agent tracing that records who reads.
type reading struct {
	agenttracing.Service
	who []any
}

func (r *reading) ToolInputs(_ context.Context, v agenttracing.Viewer, app uint, spans [][]byte, purpose string, m agenttracing.AccessMeta, each func([]byte, agenttracing.ToolInput)) error {
	r.who = []any{v, app, len(spans), purpose, m.UserEmail}
	return nil
}

func TestToolInputsOf(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	newHub(t, db)
	root := models.User{Email: "root@example.com", IsAdmin: true}
	gone := models.User{Email: "gone@example.com", IsAdmin: true, Disabled: true}
	ana := models.User{Email: "ana@example.com"}
	for _, u := range []*models.User{&root, &gone, &ana} {
		require.NoError(t, db.Create(u).Error)
	}
	tracing := &reading{Service: agenttracing.Unavailable()}
	open := ToolInputsOf(db, rbac.NewService(nil), func() agenttracing.Service { return tracing })
	for _, id := range []uint{gone.ID, ana.ID, 9999} {
		_, err := open(t.Context(), &models.WhatIfResult{ID: 5, CreatedBy: id})
		assert.ErrorIs(t, err, agenttracing.ErrForbidden)
	}
	read, err := open(t.Context(), &models.WhatIfResult{ID: 5, CreatedBy: root.ID})
	require.NoError(t, err)
	require.NoError(t, read(t.Context(), 3, [][]byte{{1}}, nil))
	assert.Equal(t, []any{agenttracing.Viewer{UserID: root.ID, AllApps: true, CanReadContent: true}, uint(3), 1, "what-if run 5", "root@example.com"}, tracing.who)
	_, err = ToolInputsOf(db, rbac.NewService(nil), agenttracing.Unavailable)(t.Context(), &models.WhatIfResult{CreatedBy: root.ID})
	assert.ErrorIs(t, err, ErrNoToolInputs)
}
