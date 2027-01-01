package agenttracing_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/services/toolrules"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	decisionTrace = "0192a4c8-7f00-7000-8000-0000000000aa"
	otherTrace    = "0192a4c8-7f00-7000-8000-0000000000bb"
	turn1         = "11111111-1111-4111-8111-11111111111a"
	turn2         = "22222222-2222-4222-8222-22222222222b"
	claude        = models.AgentTypeClaudeCode
	codex         = models.AgentTypeCodex
)

var decisionT0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// runningTracing is the Enterprise service, as far as Links asks it.
type runningTracing struct{ agenttracing.Service }

func (runningTracing) IsEnterpriseAvailable() bool { return true }
func (runningTracing) Running() bool               { return true }

type decisionFixture struct {
	*testing.T
	db *gorm.DB
	n  int
}

func eachDecisionDB(t *testing.T, fn func(f *decisionFixture)) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(append(append(models.AnalyticsModels(), models.AgentTraceModels()...), &models.ToolDecision{}, &models.ToolDecisionSettings{}, &models.ComplianceEvent{})...))
		if db.Name() == "postgres" {
			require.NoError(t, db.Exec("CREATE TABLE tool_decisions_test PARTITION OF tool_decisions DEFAULT").Error)
		}
		f := &decisionFixture{T: t, db: db}
		f.trace(decisionTrace, 1)
		fn(f)
	})
}

func (f *decisionFixture) create(row any) {
	f.Helper()
	require.NoError(f, f.db.Create(row).Error)
}

func (f *decisionFixture) trace(id string, app uint) {
	f.create(&models.AgentTraceSession{ID: id, AppID: app, Source: "declared", Status: "active", StartedAt: decisionT0,
		LastActivityAt: decisionT0, ContentMode: "off", RetentionUntil: decisionT0.AddDate(0, 0, 30)})
}

func spanID(n int) []byte  { return []byte{7: byte(n)} }
func traceID(n int) []byte { return []byte{15: byte(n)} }

// whose is who and what made a call or a decision.
type whose struct {
	app, user      uint
	session, agent string
}

var dev = whose{1, 7, "s", claude}

// call is a model call with the span n in the gateway's turn.
func (f *decisionFixture) call(w whose, trace string, n, turn int, clientTurn string) {
	f.Helper()
	at := decisionT0.Add(time.Duration(n) * time.Second)
	rec := &models.LLMChatRecord{AppID: w.app, Name: "m", TimeStamp: at, RequestID: fmt.Sprint("r", w.app, n), Currency: "USD",
		AnalyticsIdentity: models.AnalyticsIdentity{IdentityUserID: &w.user, SessionID: w.session, AgentTypeID: w.agent}}
	rec.TraceSpanID = fmt.Sprintf("%016x", n)
	f.create(rec)
	var batch models.SessionBatch
	batch.Add(rec)
	require.NoError(f, batch.Record(f.db))
	span := &models.AgentTraceSpan{AppID: w.app, UserID: w.user, SpanID: spanID(n), TraceID: traceID(turn), SessionID: trace, Kind: "llm_inference",
		Name: "chat", StartTime: at, Status: "ok", ContentState: "off"}
	if clientTurn != "" {
		span.ClientTurnID = &clientTurn
	}
	f.create(span)
}

// step is the tool step n that the call asked for.
func (f *decisionFixture) step(app uint, trace string, n, turn, askedBy int, toolCalls ...string) {
	f.Helper()
	f.create(&models.AgentTraceSpan{AppID: app, SpanID: spanID(n), TraceID: traceID(turn), SessionID: trace, ParentSpanID: spanID(askedBy), Kind: "inferred_client_tool",
		Name: "tool", StartTime: decisionT0.Add(time.Duration(n) * time.Second), Status: "ok", ContentState: "off", ToolCallIDs: toolCalls})
}

// decide stores a decision, each a second after the one before.
func (f *decisionFixture) decide(w whose, rule, toolCall, turn string, change ...func(*models.ToolDecision)) {
	f.Helper()
	f.n++
	d := &models.ToolDecision{DecisionID: fmt.Sprintf("decision-%08d", f.n), DecidedAt: decisionT0.Add(time.Duration(f.n) * time.Second), ReceivedAt: decisionT0,
		AppID: w.app, UserID: w.user, AgentType: w.agent, SessionID: w.session, ToolCallID: toolCall, TurnID: turn,
		ToolKind: "shell", PackID: "eng", RuleID: rule, Outcome: "deny", Mode: "enforce"}
	for _, c := range change {
		c(d)
	}
	f.create(d)
}

func (f *decisionFixture) read(trace string) agenttracing.TraceDecisions {
	f.Helper()
	l := agenttracing.Links{DB: f.db, Service: runningTracing{}}
	out, err := l.ToolDecisions(context.Background(), agenttracing.Viewer{AllApps: true}, trace)
	require.NoError(f, err)
	return out
}

// places says where each decision is, by its rule.
func (f *decisionFixture) places(trace string) map[string]string {
	f.Helper()
	out := map[string]string{}
	got := f.read(trace)
	assert.False(f, got.More)
	assert.Equal(f, len(got.Rows) == 0, got.Missing != "", "why there are none")
	for _, d := range got.Rows {
		place := string(d.Match)
		if d.SpanID != nil {
			place += fmt.Sprint(" span ", d.SpanID[7])
		}
		if d.TraceID != nil {
			place += fmt.Sprint(" turn ", d.TraceID[15])
		}
		out[d.RuleID] = place
	}
	return out
}

func TestToolDecisions_MatchLevels(t *testing.T) {
	eachDecisionDB(t, func(f *decisionFixture) {
		f.call(dev, decisionTrace, 1, 1, turn1)
		f.step(1, decisionTrace, 2, 1, 1, "toolu_1")
		f.call(dev, decisionTrace, 3, 2, turn2)
		f.step(1, decisionTrace, 4, 2, 9, "toolu_2", "toolu_3") // run by the gateway: its parent is another span
		f.create(&models.AgentTraceSpanLink{AppID: 1, SpanID: spanID(4), SpanStart: decisionT0, LinkedTraceID: traceID(2), LinkedSpanID: spanID(3),
			LinkType: "caused_by", Confidence: "exact", Rule: "tool_call_id"})
		f.step(1, decisionTrace, 5, 2, 9, "toolu_4") // nobody is known to have asked for it
		f.create(&models.AgentTraceSpanLink{AppID: 1, SpanID: spanID(5), SpanStart: decisionT0, LinkedTraceID: traceID(2), LinkedSpanID: spanID(3),
			LinkType: "candidate", Confidence: "weak", Rule: "mcp_name_args"})

		f.decide(dev, "step", "toolu_1", turn1)
		f.decide(dev, "step without a turn", "toolu_1", "")
		f.decide(dev, "step beats turn", "toolu_1", turn2)
		f.decide(dev, "gateway's step", "toolu_3", "")
		f.decide(dev, "denied without a step", "toolu_9", turn2)
		f.decide(dev, "turn in capitals", "", "11111111-1111-4111-8111-11111111111A")
		f.decide(dev, "asker unknown", "toolu_4", "")
		f.decide(dev, "manual compaction", "", "33333333-3333-4333-8333-333333333333")
		f.decide(dev, "no ids", "", "")
		f.decide(dev, "log only", "toolu_1", turn1, func(d *models.ToolDecision) { d.Mode, d.Outcome = "log_only", "ask" })
		f.decide(dev, "allowed", "toolu_1", turn1, func(d *models.ToolDecision) { d.Outcome = "allow" })
		f.decide(dev, "undecided", "toolu_1", turn1, func(d *models.ToolDecision) { d.Outcome = "" })

		want := map[string]string{
			"step":                  "step span 2 turn 1",
			"step without a turn":   "step span 2 turn 1",
			"step beats turn":       "step span 2 turn 1",
			"gateway's step":        "step span 4 turn 2",
			"denied without a step": "turn turn 2",
			"turn in capitals":      "turn turn 1",
			"asker unknown":         "session",
			"manual compaction":     "session",
			"no ids":                "session",
			"log only":              "step span 2 turn 1",
		}
		assert.Equal(t, want, f.places(decisionTrace))

		// A decision can come days after the trace. Its time changes nothing.
		f.decide(dev, "late", "toolu_1", turn1, func(d *models.ToolDecision) {
			d.ReceivedAt, d.DecidedAt = decisionT0.AddDate(0, 0, 5), decisionT0.AddDate(0, 0, 4)
		})
		f.decide(dev, "clock behind", "", turn2, func(d *models.ToolDecision) { d.DecidedAt = decisionT0.Add(-20 * time.Hour) })
		want["late"], want["clock behind"] = "step span 2 turn 1", "turn turn 2"
		assert.Equal(t, want, f.places(decisionTrace))
		rows := f.read(decisionTrace).Rows
		assert.Equal(t, "clock behind", rows[0].RuleID, "the oldest first")
		assert.Equal(t, "late", rows[len(rows)-1].RuleID)
	})
}

// Codex gives its hook other tool call IDs than its traffic has, and a
// sub-agent a turn of its own, in the trace's turn of the prompt.
func TestToolDecisions_Codex(t *testing.T) {
	eachDecisionDB(t, func(f *decisionFixture) {
		w := whose{1, 7, "s", codex}
		f.call(w, decisionTrace, 1, 1, turn1)
		f.step(1, decisionTrace, 2, 1, 1, "call_1")
		f.call(w, decisionTrace, 3, 1, turn2) // the sub-agent's
		f.decide(w, "main", "exec-1", turn1)
		f.decide(w, "sub-agent", "exec-2", turn2)
		f.decide(w, "elsewhere", "exec-3", "")
		assert.Equal(t, map[string]string{"main": "turn turn 1", "sub-agent": "turn turn 1", "elsewhere": "session"}, f.places(decisionTrace))
	})
}

// The IDs are the client's to choose: those of someone else lead nowhere.
func TestToolDecisions_OnlyWithinOneAppUserSessionAndAgentType(t *testing.T) {
	eachDecisionDB(t, func(f *decisionFixture) {
		f.call(dev, decisionTrace, 1, 1, turn1)
		f.step(1, decisionTrace, 2, 1, 1, "toolu_1")
		for name, w := range map[string]whose{
			"App":        {2, 7, "s", claude},
			"no App":     {0, 7, "s", claude},
			"user":       {1, 8, "s", claude},
			"no user":    {1, 0, "s", claude},
			"session":    {1, 7, "other", claude},
			"no session": {1, 7, "", claude},
			"agent type": {1, 7, "s", codex},
		} {
			f.decide(w, name, "toolu_1", turn1)
		}
		assert.Empty(t, f.places(decisionTrace))

		// A trace can have several users, and then each has their own decisions.
		colleague := whose{1, 8, "s", claude}
		f.call(colleague, decisionTrace, 3, 2, turn2)
		f.step(1, decisionTrace, 4, 2, 3, "toolu_2")
		f.decide(colleague, "own", "toolu_2", turn2)
		f.decide(colleague, "own turn", "toolu_1", turn2)
		f.decide(colleague, "nothing own", "toolu_1", turn1)
		f.decide(dev, "nothing own either", "toolu_2", turn2)
		assert.Equal(t, map[string]string{"user": "session", "own": "step span 4 turn 2", "own turn": "turn turn 2",
			"nothing own": "session", "nothing own either": "session"}, f.places(decisionTrace))
	})
}

// A coding session whose user is not known has no decisions, and neither does
// a model call whose span is of another user than its usage record.
func TestToolDecisions_UnknownUser(t *testing.T) {
	eachDecisionDB(t, func(f *decisionFixture) {
		nobody := whose{1, 0, "s", claude}
		f.call(nobody, decisionTrace, 1, 1, turn1)
		f.decide(dev, "named", "", turn1)
		f.decide(nobody, "unnamed", "", turn1)
		assert.Empty(t, f.places(decisionTrace))
		assert.Equal(t, agenttracing.NoSignedInUser, f.read(decisionTrace).Missing)

		f.call(dev, decisionTrace, 2, 2, turn2)
		f.step(1, decisionTrace, 3, 2, 2, "toolu_2")
		f.decide(dev, "span", "toolu_2", turn2)
		assert.Equal(t, map[string]string{"named": "session", "span": "step span 3 turn 2"}, f.places(decisionTrace))
		require.NoError(t, f.db.Model(&models.AgentTraceSpan{}).Where("span_id = ?", spanID(2)).Update("user_id", 8).Error)
		assert.Equal(t, map[string]string{"named": "session", "span": "session"}, f.places(decisionTrace))
	})
}

// A coding session can be in several traces. Each places what it has.
func TestToolDecisions_OtherTrace(t *testing.T) {
	eachDecisionDB(t, func(f *decisionFixture) {
		f.trace(otherTrace, 1)
		f.call(dev, decisionTrace, 1, 1, turn1)
		f.call(dev, otherTrace, 2, 2, turn2)
		f.step(1, otherTrace, 3, 2, 2, "toolu_2")
		f.decide(dev, "one", "", turn1)
		f.decide(dev, "other", "toolu_2", turn2)
		assert.Equal(t, map[string]string{"one": "turn turn 1", "other": "session"}, f.places(decisionTrace))
		assert.Equal(t, map[string]string{"one": "session", "other": "step span 3 turn 2"}, f.places(otherTrace))
	})
}

// A decision is matched by the App, user and agent that it was stored with. With
// those of another sign-in it is not, though its IDs are the same.
func TestToolDecisions_StoredWithAnotherSignIn(t *testing.T) {
	eachDecisionDB(t, func(f *decisionFixture) {
		store := func(rule string, as toolrules.Client) {
			f.Helper()
			d := &toolrules.Decision{ID: "decision-stored-" + rule, DecidedAt: decisionT0, SessionID: "s", ToolCallID: "toolu_1", TurnID: turn1,
				ToolKind: "shell", PackID: "eng", PackVersion: "1", RuleID: rule, Outcome: "deny", Mode: "enforce"}
			got, err := toolrules.Save(f.db, as, []*toolrules.Decision{d}, decisionT0.Add(time.Hour))
			require.NoError(f, err)
			require.Equal(f, 1, got.Stored)
		}
		f.call(dev, decisionTrace, 1, 1, turn1)
		f.step(1, decisionTrace, 2, 1, 1, "toolu_1")
		store("other-app", toolrules.Client{AppID: 2, UserID: 7, AgentType: claude})
		store("other-user", toolrules.Client{AppID: 1, UserID: 8, AgentType: claude})
		assert.Empty(t, f.places(decisionTrace))
		assert.Equal(t, agenttracing.NoDecisionsFound, f.read(decisionTrace).Missing)
		store("same", toolrules.Client{AppID: 1, UserID: 7, AgentType: claude})
		assert.Equal(t, map[string]string{"same": "step span 2 turn 1"}, f.places(decisionTrace))
	})
}

func TestToolDecisions_LatestOfMany(t *testing.T) {
	eachDecisionDB(t, func(f *decisionFixture) {
		f.call(dev, decisionTrace, 1, 1, turn1)
		for i := range 501 {
			f.decide(dev, fmt.Sprint(i), "", turn1)
		}
		got := f.read(decisionTrace)
		rows := got.Rows
		assert.True(t, got.More)
		require.Len(t, rows, 500)
		assert.Equal(t, []string{"1", "500"}, []string{rows[0].RuleID, rows[499].RuleID})
	})
}

// More is only about decisions that were cut, not about coding sessions.
func TestToolDecisions_ManySessions(t *testing.T) {
	eachDecisionDB(t, func(f *decisionFixture) {
		for n := 1; n <= 101; n++ {
			f.call(whose{1, 7, fmt.Sprint("s", n), claude}, decisionTrace, n, 1, "")
		}
		f.decide(whose{1, 7, "s101", claude}, "r", "", "")
		got := f.read(decisionTrace)
		assert.Len(t, got.Rows, 1)
		assert.False(t, got.More)
	})
}

// Retention can delete usage records while their trace is still there. A
// decision is then placed less exactly or not at all.
func TestToolDecisions_UsageRecordsDeleted(t *testing.T) {
	eachDecisionDB(t, func(f *decisionFixture) {
		f.call(dev, decisionTrace, 1, 1, turn1)
		f.step(1, decisionTrace, 2, 1, 1, "toolu_1")
		f.call(dev, decisionTrace, 3, 2, turn2)
		f.decide(dev, "step", "toolu_1", turn1)
		f.decide(dev, "turn", "", turn2)
		assert.Equal(t, map[string]string{"step": "step span 2 turn 1", "turn": "turn turn 2"}, f.places(decisionTrace))

		purge := func(span string) {
			require.NoError(t, f.db.Unscoped().Where("trace_span_id = ?", span).Delete(&models.LLMChatRecord{}).Error)
		}
		purge("0000000000000001")
		assert.Equal(t, map[string]string{"step": "session", "turn": "turn turn 2"}, f.places(decisionTrace))
		purge("0000000000000003")
		assert.Empty(t, f.places(decisionTrace))
		assert.Equal(t, agenttracing.NoCodingSession, f.read(decisionTrace).Missing)
	})
}

func TestToolDecisions_ClockBehind(t *testing.T) {
	eachDecisionDB(t, func(f *decisionFixture) {
		f.call(dev, decisionTrace, 1, 1, turn1)
		for rule, behind := range map[string]time.Duration{"a day": 24 * time.Hour, "more": 24*time.Hour + time.Minute} {
			f.decide(dev, rule, "", turn1, func(d *models.ToolDecision) { d.DecidedAt = decisionT0.Add(time.Second - behind) })
		}
		assert.Equal(t, map[string]string{"a day": "turn turn 1"}, f.places(decisionTrace))
	})
}

func TestToolDecisions_ScopeAndState(t *testing.T) {
	eachDecisionDB(t, func(f *decisionFixture) {
		assert.Equal(t, agenttracing.NoCodingSession, f.read(decisionTrace).Missing)
		f.call(dev, decisionTrace, 1, 1, turn1)
		assert.Equal(t, agenttracing.NoDecisionsFound, f.read(decisionTrace).Missing)
		f.decide(dev, "r", "", turn1)
		read := func(s agenttracing.Service, v agenttracing.Viewer, id string) error {
			out, err := agenttracing.Links{DB: f.db, Service: s}.ToolDecisions(context.Background(), v, id)
			if err != nil {
				assert.Empty(t, out)
			}
			return err
		}
		all := agenttracing.Viewer{AllApps: true}
		assert.NoError(t, read(runningTracing{}, agenttracing.Viewer{AppIDs: []uint{1}}, decisionTrace))
		assert.ErrorIs(t, read(runningTracing{}, agenttracing.Viewer{AppIDs: []uint{2}}, decisionTrace), agenttracing.ErrNotFound)
		assert.ErrorIs(t, read(runningTracing{}, all, otherTrace), agenttracing.ErrNotFound)
		assert.ErrorIs(t, read(agenttracing.Unavailable(), all, decisionTrace), agenttracing.ErrEnterpriseFeature)
	})
}
