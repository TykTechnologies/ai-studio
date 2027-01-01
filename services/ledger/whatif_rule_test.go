package ledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func toolRuleOf(pattern string) models.WhatIfLever {
	return models.WhatIfLever{ID: LeverToolRule, Params: map[string]any{"rule": pattern, "outcome": "deny"}}
}

// asksFor is a model's answer that calls these tools.
func asksFor(tools ...string) obj {
	var content []obj
	for i, name := range tools {
		content = append(content, obj{"type": "tool_use", "id": fmt.Sprint("t", i, name), "name": name, "input": obj{"secret": "do not keep"}})
	}
	return obj{"role": "assistant", "content": content}
}

// named gives the requests of a gateway ids of their own, as real ones have.
func named(g *gateway) sessionRows {
	rows := g.arrived()
	for i := range rows.records {
		r := &rows.records[i]
		r.RequestID = g.id + "-" + r.RequestID
		r.TraceSpanID = traceSpan(r.RequestID)
	}
	for i := range rows.calls {
		rows.calls[i].RequestID = g.id + "-" + rows.calls[i].RequestID
	}
	return rows
}

// traceSpan is the span of a request's model call in agent tracing.
func traceSpan(request string) string {
	sum := sha256.Sum256([]byte(request))
	return hex.EncodeToString(sum[:8])
}

func (h *hub) recordID(request string) uint {
	h.t.Helper()
	var r models.LLMChatRecord
	require.NoError(h.t, h.db.Select("id").Where("request_id = ?", request).First(&r).Error)
	return r.ID
}

// matched are the calls of a result, as "record tool", and "?" for those that are
// not evaluable.
func matched(m *models.WhatIfMatches) map[uint][]string {
	out := map[uint][]string{}
	for _, s := range m.Sessions {
		for _, c := range s.Calls {
			text := fmt.Sprint(c.RecordID, " ", c.Tool)
			if c.NotEvaluable {
				text += "?"
			}
			out[s.SessionRollupID] = append(out[s.SessionRollupID], text)
		}
	}
	return out
}

func TestWhatIfRule_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		noNetwork(t)
		ask := user("go")
		a := h.session("a")
		a.at = today().Add(time.Hour)
		first := asksFor("mcp__jira__delete_issue", "Read", "mcp__jira__search")
		a.call(ask, first)
		// What was asked for before comes again in every request.
		again := asksFor("mcp__jira/delete_issue", "mcp__jira__delete_issue")
		a.call(ask, first, toolResult("t0mcp__jira__delete_issue", "x"), again)
		// After a compaction, and from a gateway that restarted.
		a.restart(1)
		a.call(user("summary"), first, toolResult("t0mcp__jira__delete_issue", "x"), assistant("done"))
		b := h.session("b")
		b.at = today().Add(2 * time.Hour)
		b.call(ask, asksFor("mcp__wiki__delete_page", "mcp__jira__search"))
		c := h.session("c")
		c.at = today().Add(3 * time.Hour)
		c.call(ask, asksFor("mcp__jira__delete_board"))
		for _, g := range []*gateway{a, b, c} {
			h.put(named(g))
		}
		h.work()
		id := map[string]uint{}
		for _, s := range []string{"a", "b", "c"} {
			rollup, _ := h.stored(s)
			id[s] = rollup.ID
		}
		call := func(request, tool string) string { return fmt.Sprint(h.recordID(request), " ", tool) }
		inA := []string{call("a-req-2", "mcp__jira/delete_issue"), call("a-req-2", "mcp__jira__delete_issue"), call("a-req-1", "mcp__jira__delete_issue")}

		run := whatIf(t, db, theDay(), toolRuleOf("mcp:jira/delete_*"), toolRuleOf("mcp:*/delete_*"), toolRuleOf("mcp:mail/*"))
		l := run.Levers[0]
		require.NotNil(t, l.Matches)
		assert.Equal(t, contextledger.LevelLedger, l.Level)
		assert.Equal(t, []any{models.WhatIfReason(""), (*models.WhatIfTotals)(nil), (*models.WhatIfTotals)(nil)}, []any{l.Skipped, l.Baseline, l.Projected}, "it has no costs")
		m := *l.Matches
		assert.Equal(t, map[uint][]string{id["a"]: inA, id["c"]: {call("c-req-1", "mcp__jira__delete_board")}}, matched(&m))
		assert.Equal(t, []int64{5, 5, 7, 4, 0}, []int64{m.Calls, m.CheckedCalls, m.ToolCalls, m.Matched, m.NotEvaluable})
		assert.Equal(t, 2, m.SessionCount)
		assert.Equal(t, id["a"], m.Sessions[0].SessionRollupID, "most matches first")
		assert.Empty(t, m.Incomplete)
		assert.Equal(t, 3, run.Levers[1].Matches.SessionCount)
		none := run.Levers[2].Matches
		require.NotNil(t, none)
		assert.Equal(t, []any{int64(0), int64(5), []models.WhatIfMatchedSession(nil)}, []any{none.Matched, none.CheckedCalls, none.Sessions})

		// Sessions that were chosen, one of them gone.
		run = whatIf(t, db, models.WhatIfScope{SessionRollupIDs: []uint{id["b"], id["a"], 9999}}, toolRuleOf("mcp:jira/delete_*"))
		m = *run.Levers[0].Matches
		assert.Equal(t, map[uint][]string{id["a"]: inA}, matched(&m))
		assert.Equal(t, []int64{4, 4, 3}, []int64{m.Calls, m.CheckedCalls, m.Matched})
		assert.Equal(t, []models.WhatIfReason{models.WhatIfSessionGone}, m.Incomplete)

		// The filters of a period are those of its calls.
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Where("request_id = ?", "a-req-2").Update("project_id", 7).Error)
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			return models.RequestLedgerRoll(tx, models.SessionKey{AppID: 1, UserID: 2, SessionID: "a"}, today(), h.at)
		}))
		h.work()
		project := uint(7)
		m = *whatIf(t, db, theDay(func(s *models.WhatIfScope) { s.ProjectID = &project }), toolRuleOf("mcp:jira/delete_*")).Levers[0].Matches
		assert.Equal(t, map[uint][]string{id["a"]: inA[:2]}, matched(&m))
		assert.Equal(t, []int64{1, 1}, []int64{m.Calls, m.CheckedCalls})
		l = whatIf(t, db, theDay(func(s *models.WhatIfScope) { s.AgentType = "codex" }), toolRuleOf("mcp:jira/*")).Levers[0]
		assert.Equal(t, models.WhatIfNoCalls, l.Skipped)
		assert.Nil(t, l.Matches, "not 0 blocked")
	})
}

// A result that is not of all calls says so.
func TestWhatIfRule_Incomplete(t *testing.T) {
	setup := func(t *testing.T) (*hub, *gateway) {
		h := newHub(t, pgtest.OpenSQLite(t))
		g := h.session("a")
		g.at = today().Add(time.Hour)
		for range 4 {
			g.at = g.at.Add(30 * time.Minute)
			g.call(user("go"), asksFor("mcp__jira__delete_issue"))
		}
		return h, g
	}
	limits := func(t *testing.T, rows int, d time.Duration) {
		old := ruleLimits
		ruleLimits = ruleLimit{rows, d}
		t.Cleanup(func() { ruleLimits = old })
	}
	deleteIssue := toolRuleOf("mcp:jira/delete_*")
	both := func(t *testing.T, h *hub, check func(*testing.T, models.WhatIfLever)) {
		h.work()
		rollup, _ := h.stored("a")
		for name, scope := range map[string]models.WhatIfScope{"period": theDay(), "session": {SessionRollupIDs: []uint{rollup.ID}}} {
			t.Run(name, func(t *testing.T) { check(t, whatIf(t, h.db, scope, deleteIssue).Levers[0]) })
		}
	}

	t.Run("lost calls", func(t *testing.T) {
		h, g := setup(t)
		g.lost = map[uint]bool{2: true}
		h.put(named(g))
		both(t, h, func(t *testing.T, l models.WhatIfLever) {
			assert.Equal(t, []int64{4, 3, 3}, []int64{l.Matches.Calls, l.Matches.CheckedCalls, l.Matches.Matched}, "the answers of the others are known")
		})
	})
	t.Run("rows", func(t *testing.T) {
		h, g := setup(t)
		h.put(named(g))
		limits(t, 3, time.Minute)
		both(t, h, func(t *testing.T, l models.WhatIfLever) {
			assert.Equal(t, []int64{4, 3, 3}, []int64{l.Matches.Calls, l.Matches.CheckedCalls, l.Matches.Matched})
			assert.Equal(t, []models.WhatIfReason{models.WhatIfRowLimit}, l.Matches.Incomplete)
			assert.Equal(t, h.recordID("a-req-4"), l.Matches.Sessions[0].Calls[0].RecordID, "the newest are checked")
		})
	})
	t.Run("time", func(t *testing.T) {
		h, g := setup(t)
		h.put(named(g))
		limits(t, 100, 0)
		both(t, h, func(t *testing.T, l models.WhatIfLever) {
			assert.Equal(t, models.WhatIfTimeLimit, l.Skipped)
			assert.Nil(t, l.Matches, "not 0 blocked")
		})
	})
	t.Run("retention", func(t *testing.T) {
		h, g := setup(t)
		old := h.session("old")
		old.at = today().AddDate(0, 0, -20)
		old.call(user("go"), asksFor("mcp__jira__delete_issue"))
		h.put(named(g))
		h.put(named(old))
		h.work()
		days := func(s *models.WhatIfScope) { from := today().AddDate(0, 0, -30); s.From = &from }
		// Blocks go before their calls: for a while there are calls without them.
		require.NoError(t, h.db.Exec("DELETE FROM ledger_blocks WHERE called_at < ?", today()).Error)
		m := whatIf(t, h.db, theDay(days), deleteIssue).Levers[0].Matches
		assert.Equal(t, []int64{5, 4, 4}, []int64{m.Calls, m.CheckedCalls, m.Matched})
		assert.Equal(t, []models.WhatIfReason{models.WhatIfRawExpired}, m.Incomplete)
		rollup, _ := h.stored("old")
		l := whatIf(t, h.db, models.WhatIfScope{SessionRollupIDs: []uint{rollup.ID}}, deleteIssue).Levers[0]
		assert.Equal(t, models.WhatIfRawExpired, l.Skipped)
		assert.Nil(t, l.Matches)
	})
}

// Newer calls of others don't use up the limit of a run for one project or agent type.
func TestWhatIfRule_LimitOfAScope_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		old := ruleLimits
		ruleLimits = ruleLimit{4, time.Minute}
		t.Cleanup(func() { ruleLimits = old })
		for i, session := range []string{"mine", "others"} {
			g := h.session(session)
			g.at = today().Add(time.Hour + time.Duration(i)*time.Minute)
			for range 4 {
				g.call(user("go"), asksFor("mcp__jira__delete_issue"))
			}
			rows, project := named(g), uint(7+i)
			for j := range rows.records {
				r := &rows.records[j]
				r.ProjectID, r.AgentTypeID, r.AgentTypeSource = &project, "claude_code", string(authidentity.AgentTypeDetected)
				if session == "mine" { // the client can spell it in two ways
					r.AgentTypeID, r.AgentTypeSource = []string{"acme-bot", "acme_bot"}[j%2], string(authidentity.AgentTypeDeclared)
				}
			}
			h.put(rows)
		}
		h.work()
		mine, _ := h.stored("mine")
		project, none := uint(7), uint(0)
		for name, filter := range map[string]func(*models.WhatIfScope){
			"project":    func(s *models.WhatIfScope) { s.ProjectID = &project },
			"agent type": func(s *models.WhatIfScope) { s.AgentType = "acme_bot" },
			"both":       func(s *models.WhatIfScope) { s.ProjectID, s.AgentType = &project, "acme_bot" },
		} {
			m := whatIf(t, db, theDay(filter), toolRuleOf("mcp:jira/*")).Levers[0].Matches
			require.NotNil(t, m, name)
			assert.Equal(t, []int64{4, 4, 4}, []int64{m.Calls, m.CheckedCalls, m.Matched}, name)
			assert.Empty(t, m.Incomplete, name)
			assert.Equal(t, mine.ID, m.Sessions[0].SessionRollupID, name)
		}
		// The calls without a project are those of project 0.
		require.NoError(t, db.Exec("UPDATE llm_chat_records SET project_id = NULL WHERE project_id = 7").Error)
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			return models.RequestLedgerRoll(tx, models.SessionKey{AppID: 1, UserID: 2, SessionID: "mine"}, today(), h.at)
		}))
		h.work()
		m := whatIf(t, db, theDay(func(s *models.WhatIfScope) { s.ProjectID = &none }), toolRuleOf("mcp:jira/*")).Levers[0].Matches
		require.NotNil(t, m)
		assert.Equal(t, []int64{4, 4}, []int64{m.CheckedCalls, m.Matched})
	})
}

// Each call counts once, however many are read at a time: also those of one moment, of one
// request, and with an id that does not say when they were.
func TestWhatIfRule_Pages_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		old := rulePage
		t.Cleanup(func() { rulePage = old })
		asked := map[string][]string{}
		for _, session := range []string{"a", "b"} {
			g := h.session(session)
			g.at = today().Add(-7 * time.Minute) // two days
			for i := range 12 {
				g.call(user("go"), asksFor(fmt.Sprint("mcp__jira__", session, i)))
			}
			rows, ids := named(g), map[string][]byte{}
			require.Len(t, rows.calls, 12)
			for i := range rows.calls {
				c, r := &rows.calls[i], &rows.records[i]
				c.CalledAt = rows.calls[i/4*4].CalledAt
				c.OutputTokens, r.ResponseTokens = int64(i+1), i+1
				if i%4 == 2 { // of the request of the call before it
					c.RequestID, r.RequestID = rows.calls[i-1].RequestID, rows.records[i-1].RequestID
				}
				id := sha256.Sum256([]byte(fmt.Sprint(session, i))) // at any time
				switch i % 3 {
				case 1: // as from a clock that is some days wrong
					id = [32]byte(slices.Concat(c.CallID[:16], id[:16]))
					binary.BigEndian.PutUint32(id[:4], binary.BigEndian.Uint32(id[:4])+uint32(10000*(6-i)))
				case 2:
					continue
				}
				ids[string(c.CallID)] = id[:16]
			}
			renamed := func(id []byte) []byte {
				if to := ids[string(id)]; to != nil {
					return to
				}
				return id
			}
			for i := range rows.calls {
				c := &rows.calls[i]
				c.CallID, c.ParentCallID, c.StaticCallID = renamed(c.CallID), renamed(c.ParentCallID), renamed(c.StaticCallID)
			}
			for i := range rows.blocks {
				b := &rows.blocks[i]
				b.CallID = renamed(b.CallID)
				b.CalledAt = rows.calls[slices.IndexFunc(rows.calls, func(c models.LedgerCall) bool { return bytes.Equal(c.CallID, b.CallID) })].CalledAt
			}
			h.put(rows)
			for i := range rows.records {
				asked[session] = append(asked[session], fmt.Sprint(rows.records[i].ID, " mcp__jira__", session, i))
			}
		}
		h.work()
		var rollups []uint
		want := map[uint][]string{}
		for _, session := range []string{"a", "b"} {
			rollup, _ := h.stored(session)
			rollups = append(rollups, rollup.ID)
			want[rollup.ID] = asked[session]
		}
		both := theDay(func(s *models.WhatIfScope) { from := yesterday(); s.From = &from })
		for name, scope := range map[string]models.WhatIfScope{"period": both, "sessions": {SessionRollupIDs: rollups}} {
			for _, rulePage = range []int{1, 2, 3, 4, 5, 7, 24, 5000} {
				m := whatIf(t, db, scope, toolRuleOf("mcp:jira/*")).Levers[0].Matches
				require.NotNil(t, m)
				assert.Equal(t, []int64{24, 24, 24}, []int64{m.Calls, m.CheckedCalls, m.Matched}, "%s, pages of %d", name, rulePage)
				assert.Empty(t, m.Incomplete)
				for id, calls := range matched(m) {
					assert.ElementsMatch(t, want[id], calls, "%s, pages of %d", name, rulePage)
				}
				for _, s := range m.Sessions {
					assert.True(t, slices.IsSortedFunc(s.Calls, func(a, b models.WhatIfMatchedCall) int { return b.At.Compare(a.At) }), "newest first")
				}
			}
		}
	})
}

// A call that comes again with the id of another of its session counts once, as in the
// session's figures: the first one. An App can't take away another session's calls so.
func TestWhatIfRule_RepeatedID_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		old := rulePage
		t.Cleanup(func() { rulePage = old })
		h := newHub(t, db)
		for i, session := range []string{"own requests", "one request"} {
			g := h.session(session)
			g.at = today().Add(time.Duration(1+i) * time.Hour)
			for j := range 3 {
				g.call(user("go"), asksFor(fmt.Sprint("mcp__jira__", j)))
			}
			rows := named(g)
			require.Len(t, rows.calls, 3)
			// again is a batch with call j once more, at another time.
			again := func(j int, session string, later time.Duration, tool string) sessionRows {
				c, r := rows.calls[j], rows.records[j]
				c.SessionID, r.SessionID = session, session
				c.CalledAt, r.TimeStamp = c.CalledAt.Add(later), r.TimeStamp.Add(later)
				c.OutputTokens, r.ResponseTokens = c.OutputTokens+1, r.ResponseTokens+1
				if i == 0 || session != rows.calls[j].SessionID {
					c.RequestID += tool
					r.RequestID = c.RequestID
				}
				out := sessionRows{calls: []models.LedgerCall{c}, records: []models.LLMChatRecord{r}}
				for _, b := range rows.blocks {
					if bytes.Equal(b.CallID, c.CallID) {
						b.CalledAt = c.CalledAt
						if b.Kind == contextledger.KindToolCall {
							b.Name = "mcp__jira__" + tool
						}
						out.blocks = append(out.blocks, b)
					}
				}
				return out
			}
			batches := []sessionRows{again(1, session, 10*time.Minute, "later"), again(2, session, -24*time.Hour, "earlier"), again(0, "other "+session, 20*time.Minute, "other")}
			h.put(rows)
			for _, b := range batches {
				h.put(b)
			}
		}
		h.work()
		var ids []uint
		want := map[uint][]string{}
		for session, tools := range map[string][]string{"own requests": {"0", "1", "earlier"}, "other own requests": {"other"}, "one request": {"0", "1", "earlier"}, "other one request": {"other"}} {
			rollup, _ := h.stored(session)
			assert.EqualValues(t, len(tools), rollup.CoveredCalls, session)
			ids, want[rollup.ID] = append(ids, rollup.ID), tools
		}
		both := theDay(func(s *models.WhatIfScope) { from := yesterday(); s.From = &from })
		for name, scope := range map[string]models.WhatIfScope{"period": both, "sessions": {SessionRollupIDs: ids}} {
			for _, rulePage = range []int{1, 2, 3, 5000} {
				m := whatIf(t, db, scope, toolRuleOf("mcp:jira/*")).Levers[0].Matches
				require.NotNil(t, m)
				assert.Equal(t, []int64{12, 8, 8, 8}, []int64{m.Calls, m.CheckedCalls, m.ToolCalls, m.Matched}, "%s, pages of %d", name, rulePage)
				for _, s := range m.Sessions {
					var tools []string
					for _, c := range s.Calls {
						tools = append(tools, strings.TrimPrefix(c.Tool, "mcp__jira__"))
					}
					assert.ElementsMatch(t, want[s.SessionRollupID], tools, "%s, pages of %d", name, rulePage)
				}
			}
		}
	})
}

// The calls of one request have their own records, in the order they were made, also when
// the tokens don't tell them apart or are not those of the records, and on other pages.
func TestWhatIfRule_CallsOfARequest(t *testing.T) {
	old := rulePage
	t.Cleanup(func() { rulePage = old })
	for tokens, more := range map[string]int{"equal tokens": 0, "other tokens": 1000} {
		h := newHub(t, pgtest.OpenSQLite(t))
		g := h.session("a")
		g.at = today().Add(time.Hour)
		for i := range 5 {
			g.at = g.at.Add(5 * time.Minute)
			g.call(user("go"), asksFor(fmt.Sprint("mcp__jira__", i)))
		}
		rows := named(g)
		for i := range rows.calls {
			c, r := &rows.calls[i], &rows.records[i]
			c.RequestID, r.RequestID = "one", "one"
			c.UncachedTokens, c.CacheReadTokens, c.CacheWriteTokens, c.OutputTokens = 10, 0, 0, 5
			r.PromptTokens, r.CacheReadPromptTokens, r.CacheWritePromptTokens, r.ResponseTokens = 10, 0, 0, 5+more
		}
		h.put(rows)
		h.work()
		rollup, _ := h.stored("a")
		var want []string
		for i := range rows.records {
			want = append(want, fmt.Sprint(rows.records[i].ID, " mcp__jira__", i))
		}
		for name, scope := range map[string]models.WhatIfScope{"period": theDay(), "session": {SessionRollupIDs: []uint{rollup.ID}}} {
			for _, rulePage = range []int{1, 2, 3, 5000} {
				m := whatIf(t, h.db, scope, toolRuleOf("mcp:jira/*")).Levers[0].Matches
				require.NotNil(t, m)
				assert.Equal(t, []int64{5, 5, 5}, []int64{m.Calls, m.CheckedCalls, m.Matched}, "%s, %s, pages of %d", tokens, name, rulePage)
				assert.ElementsMatch(t, want, matched(m)[rollup.ID], "%s, %s, pages of %d", tokens, name, rulePage)
			}
		}
	}
}

// The limit is that of all pages together, and a session's list has its newest calls in
// whatever order they are read.
func TestWhatIfRule_LimitsOfPages(t *testing.T) {
	old, limits := rulePage, ruleLimits
	t.Cleanup(func() { rulePage, ruleLimits = old, limits })
	h := newHub(t, pgtest.OpenSQLite(t))
	g := h.session("a")
	g.at = today().Add(time.Hour)
	const n = maxWhatIfItems + 10
	for range n {
		g.call(user("go"), asksFor("mcp__jira__x"))
	}
	rows := named(g)
	for i := range rows.calls { // the ids in the opposite order
		id := binary.BigEndian.AppendUint64(make([]byte, 8), uint64(n-i))
		for j := range rows.blocks {
			if bytes.Equal(rows.blocks[j].CallID, rows.calls[i].CallID) {
				rows.blocks[j].CallID = id
			}
		}
		rows.calls[i].CallID, rows.calls[i].ParentCallID, rows.calls[i].StaticCallID = id, nil, id
	}
	h.put(rows)
	h.work()
	rollup, _ := h.stored("a")
	for name, scope := range map[string]models.WhatIfScope{"period": theDay(), "session": {SessionRollupIDs: []uint{rollup.ID}}} {
		for _, rulePage = range []int{2, 7, 5000} {
			ruleLimits.calls = n
			m := whatIf(t, h.db, scope, toolRuleOf("mcp:jira/*")).Levers[0].Matches
			require.NotNil(t, m)
			assert.Empty(t, m.Incomplete)
			require.Len(t, m.Sessions[0].Calls, maxWhatIfItems)
			for i, c := range m.Sessions[0].Calls {
				assert.Equal(t, h.recordID(fmt.Sprint("a-req-", n-i)), c.RecordID, "%s, pages of %d", name, rulePage)
			}
			ruleLimits.calls = 5
			m = whatIf(t, h.db, scope, toolRuleOf("mcp:jira/*")).Levers[0].Matches
			require.NotNil(t, m)
			assert.Equal(t, []int64{n, 5, 5}, []int64{m.Calls, m.CheckedCalls, m.Matched}, "%s, pages of %d", name, rulePage)
			assert.Equal(t, []models.WhatIfReason{models.WhatIfRowLimit}, m.Incomplete)
		}
	}
}

// The sessions of all rules are looked up together, and each is its own App's and user's.
func TestFinishRules_Sessions(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	newHub(t, db)
	s, want := &whatIfScope{}, map[models.SessionKey]uint{}
	for app := uint(1); app <= 2; app++ {
		for person := uint(1); person <= 2; person++ {
			one := models.LedgerSessionRollup{AppID: app, UserID: person, SessionID: "same", StartedAt: today(), EndedAt: today()}
			if app != person {
				require.NoError(t, db.Create(&one).Error)
			}
			want[sessionOf(&one)] = one.ID // 0 if it has none
		}
	}
	for range 3 {
		r := &ruleRun{out: &models.WhatIfLever{}, found: map[models.SessionKey]*models.WhatIfMatchedSession{}}
		for key := range want {
			r.found[key] = &models.WhatIfMatchedSession{Matched: int64(10*key.AppID + key.UserID), Calls: []models.WhatIfMatchedCall{{At: today()}}}
		}
		s.rules = append(s.rules, r)
	}
	queries := 0
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:count", func(*gorm.DB) { queries++ }))
	require.NoError(t, s.finishRules(db, 4, 4, nil))
	assert.Equal(t, 1, queries)
	for _, r := range s.rules {
		var ids []uint
		for _, one := range r.out.Matches.Sessions {
			ids = append(ids, one.SessionRollupID)
		}
		assert.Equal(t, []uint{0, want[models.SessionKey{AppID: 2, UserID: 1, SessionID: "same"}], want[models.SessionKey{AppID: 1, UserID: 2, SessionID: "same"}], 0}, ids)
	}
}

// A call belongs to the day of its chat record, as in the daily figures.
func TestWhatIfRule_EdgeOfPeriod(t *testing.T) {
	h := newHub(t, pgtest.OpenSQLite(t))
	g := h.session("a") // starts three minutes before midnight
	for range 4 {
		g.call(user("go"), asksFor("mcp__jira__delete_issue"))
	}
	h.put(named(g))
	h.work()
	yesterdays := func(s *models.WhatIfScope) { from, to := yesterday(), today(); s.From, s.To = &from, &to }
	for name, want := range map[string]struct {
		scope    models.WhatIfScope
		requests []string
	}{"yesterday": {theDay(yesterdays), []string{"a-req-2", "a-req-1"}}, "today": {theDay(), []string{"a-req-4", "a-req-3"}}} {
		m := whatIf(t, h.db, want.scope, toolRuleOf("mcp:jira/*")).Levers[0].Matches
		require.NotNil(t, m, name)
		assert.Equal(t, []int64{2, 2, 2}, []int64{m.Calls, m.CheckedCalls, m.Matched}, name)
		for i, request := range want.requests {
			assert.Equal(t, h.recordID(request), m.Sessions[0].Calls[i].RecordID, name)
		}
		assert.Empty(t, m.Incomplete, name)
	}
}

// An edge reports its request ids itself, so that two Apps can have the same one.
func TestWhatIfRule_RequestIDOfTwoApps(t *testing.T) {
	h := newHub(t, pgtest.OpenSQLite(t))
	record := map[string]uint{}
	for i, session := range []string{"a", "b"} {
		g := h.session(session)
		g.at = today().Add(time.Hour + time.Duration(i)*time.Minute)
		g.call(user("go"), asksFor("mcp__jira__delete_issue"))
		rows, project := g.arrived(), uint(7+i)
		rows.records[0].AppID, rows.calls[0].AppID, rows.records[0].ProjectID = uint(1+i), uint(1+i), &project
		h.put(rows)
		record[session] = rows.records[0].ID
	}
	h.work()
	for i, session := range []string{"a", "b"} {
		rollup, _ := h.stored(session)
		project := uint(7 + i)
		for name, scope := range map[string]models.WhatIfScope{
			"session": {SessionRollupIDs: []uint{rollup.ID}},
			"project": theDay(func(s *models.WhatIfScope) { s.ProjectID = &project }),
		} {
			m := whatIf(t, h.db, scope, toolRuleOf("mcp:jira/*")).Levers[0].Matches
			require.NotNil(t, m, name)
			assert.Equal(t, map[uint][]string{rollup.ID: {fmt.Sprint(record[session], " mcp__jira__delete_issue")}}, matched(m), "%s of %s", name, session)
			assert.Equal(t, []int64{1, 1}, []int64{m.Calls, m.CheckedCalls}, "%s of %s", name, session)
		}
	}
}

// Long lists are cut, and their counts are not.
func TestWhatIfRule_Lists(t *testing.T) {
	h := newHub(t, pgtest.OpenSQLite(t))
	g := h.session("a")
	g.at = today().Add(time.Hour)
	many := make([]string, maxWhatIfItems+5)
	for i := range many {
		many[i] = "mcp__jira__delete_issue"
	}
	g.call(user("go"), asksFor(many...))
	h.put(named(g))
	for i := range maxWhatIfItems {
		g := h.session(fmt.Sprint("s", i))
		g.at = today().Add(2 * time.Hour)
		g.call(user("go"), asksFor("mcp__jira__delete_issue"))
		h.put(named(g))
	}
	h.work()
	m := whatIf(t, h.db, theDay(), toolRuleOf("mcp:jira/*")).Levers[0].Matches
	assert.Equal(t, int64(2*maxWhatIfItems+5), m.Matched)
	assert.Equal(t, maxWhatIfItems+1, m.SessionCount)
	assert.Len(t, m.Sessions, maxWhatIfItems)
	assert.Equal(t, int64(maxWhatIfItems+5), m.Sessions[0].Matched)
	assert.Len(t, m.Sessions[0].Calls, maxWhatIfItems)
}

func TestWhatIfRule_Names(t *testing.T) {
	const yes, no, unclear = ruleMatches, ruleSilent, ruleUnclear
	const noHook, input, inside, unknown = models.WhatIfNoHook, models.WhatIfInputNotCaptured, models.WhatIfCallsInside, models.WhatIfAgentUnknown
	for _, c := range []struct {
		agent, rule, tool string
		mcp               bool
		want              ruleVerdict
		reason            models.WhatIfReason
	}{
		{"claude_code", "mcp:jira/delete_*", "mcp__jira__delete_issue", true, yes, ""},
		{"claude_code", "mcp:jira/delete_*", "mcp__jira/delete_issue", true, yes, ""},
		{"claude_code", "mcp:jira/delete_*", "mcp__jira__search", true, no, ""},
		{"claude_code", "mcp:my.server/*", "mcp__my_server__x", true, yes, ""},
		// The hook denies when any of the servers that it can be is denied.
		{"claude_code", "mcp:a/*", "mcp__a__b__c", true, yes, ""},
		{"claude_code", "mcp:a__b/*", "mcp__a__b__c", true, yes, ""},
		{"claude_code", "mcp:b/*", "mcp__a__b__c", true, no, ""},
		// The arguments name the server, and the ledger does not have them.
		{"claude_code", "mcp:jira/*", "ReadMcpResourceTool", true, unclear, input},
		{"claude_code", "mcp:jira/delete_*", "ReadMcpResourceTool", true, no, ""},
		// Tools whose calls no hook decides about: of another agent, or run by the vendor.
		{"opencode", "mcp:jira/*", "jira__search", true, unclear, noHook},
		{"gemini_cli", "mcp:jira/*", "mcp_jira_search", true, unclear, noHook},
		{"gemini_cli", "mcp:jira/*", "mcp__jira__search", true, unclear, noHook},
		{"opencode", "mcp:jira/*", "mcp__jira__search", true, unclear, noHook},
		{"opencode", "mcp:jira/*", "mcp__wiki__search", true, no, ""},
		{"claude_code", "mcp:jira/*", "jira/search", true, unclear, noHook},
		{"", "mcp:jira/delete_*", "mcp_jira_search", true, no, ""},
		// It is not known which agent it is, so it can be one that has a hook, and whose
		// tool calls others.
		{"", "mcp:jira/*", "jira__search", true, unclear, unknown},
		{"", "mcp:jira/*", "use_tool", true, unclear, unknown},
		{"", "mcp:jira/*", "exec", true, unclear, unknown},
		{"", "mcp:jira/*", "functions/exec", true, unclear, unknown},
		{"generic", "mcp:jira/*", "use_tool", true, unclear, unknown},
		{"acme_agent", "mcp:jira/*", "exec", true, unclear, unknown},
		{"", "mcp:jira/*", "Read", false, no, ""},
		{"opencode", "mcp:jira/*", "use_tool", false, no, ""},
		{"claude_code", "mcp:jira/*", "Read", false, no, ""},
		{"claude_code", "mcp:*/*", "Read", false, no, ""},
		{"claude_code", "mcp:*/*", "mcp__jira", true, no, ""},
		// Codex: the hook gets what the code calls, one by one.
		{"codex", "mcp:jira/*", "exec", true, unclear, inside},
		{"codex", "mcp:jira/*", "functions/exec", true, unclear, inside},
		{"codex", "mcp:jira/*", "exec_command", false, no, ""},
		{"opencode", "mcp:jira/*", "exec", false, no, ""},
		// Grok Build names the server first, and has a tool that calls the others.
		{"grok_build", "mcp:jira/delete_*", "jira__delete_issue", true, yes, ""},
		{"grok_build", "mcp:jira/delete_*", "jira__search", true, no, ""},
		{"grok_build", "mcp:mcp/*", "mcp__jira__search", true, yes, ""},
		{"grok_build", "mcp:jira/*", "use_tool", true, unclear, input},
		{"codex", "mcp:jira/*", "use_tool", false, no, ""},
	} {
		l, err := leverOf(LeverToolRule, toolRuleOf(c.rule).Params)
		require.NoError(t, err, c.rule)
		got := l.(*toolRule).judge(c.agent, c.tool)
		assert.Equal(t, []any{c.mcp, c.want, c.reason}, []any{got.about, got.verdict, got.reason}, "%s on %s of %q", c.rule, c.tool, c.agent)
	}
}

// The same name can be something else for another agent.
func TestWhatIfRule_NamesOfAgents(t *testing.T) {
	l, err := leverOf(LeverToolRule, toolRuleOf("mcp:jira/*").Params)
	require.NoError(t, err)
	rule := l.(*toolRule)
	for range 2 { // also when it is known
		assert.True(t, rule.judge("codex", "exec").about)
		assert.False(t, rule.judge("claude_code", "exec").about)
	}
}

// What the code of a tool calls is not known, or which agent asks for it, so that no
// matches is no answer.
func TestWhatIfRule_CallsInside(t *testing.T) {
	for agentType, reason := range map[string]models.WhatIfReason{"codex": models.WhatIfCallsInside, "": models.WhatIfAgentUnknown} {
		h := newHub(t, pgtest.OpenSQLite(t))
		g := h.session("a")
		g.at = today().Add(time.Hour)
		g.call(user("go"), asksFor("exec", "exec"))
		rows := named(g)
		for i := range rows.records {
			rows.records[i].AgentTypeID = agentType
		}
		h.put(rows)
		h.work()
		m := whatIf(t, h.db, theDay(), toolRuleOf("mcp:jira/*")).Levers[0].Matches
		require.NotNil(t, m, agentType)
		assert.Equal(t, []int64{2, 0, 2}, []int64{m.ToolCalls, m.Matched, m.NotEvaluable}, agentType)
		assert.Equal(t, []models.WhatIfUnclear{{Reason: reason, Calls: 2}}, m.Reasons, agentType)
	}
}

func TestCheckWhatIf_Rule(t *testing.T) {
	require.NoError(t, CheckWhatIf(theDay(), []models.WhatIfLever{toolRuleOf("mcp:jira/*"), {ID: LeverToolRule, Params: map[string]any{"rule": "mcp:*/x", "outcome": "ask"}}, toolRuleOf("shell:git *"), toolRuleOf("read:~/.ssh/**")}))
	for name, params := range map[string]map[string]any{
		"none":       nil,
		"no outcome": {"rule": "mcp:jira/*"},
		"allow":      {"rule": "mcp:jira/*", "outcome": "allow"},
		"grammar":    {"rule": "jira", "outcome": "deny"},
		"too long":   {"rule": "mcp:jira/" + strings.Repeat("x", 255), "outcome": "deny"},
	} {
		assert.ErrorIs(t, CheckWhatIf(theDay(), []models.WhatIfLever{{ID: LeverToolRule, Params: params}}), ErrInvalidWhatIf, name)
	}
}
