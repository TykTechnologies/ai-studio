package ledger

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolcall"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Which recorded tool calls a rule of a policy would have stopped. The raw ledger
// has the name of every tool that a model asked for, which is all that a rule
// about MCP tools needs. The others need the call's input too (whatif_input.go).
// A model call counts as checked when its row is there: the tools it asked for are
// then known, whatever became of the calls before it.

// ruleLimit is how much of the ledger one run looks at, for all its rules.
type ruleLimit struct {
	calls int
	time  time.Duration
}

var ruleLimits = ruleLimit{500_000, 5 * time.Minute}

// ruleSlack is how long before its chat record a call can have started.
const ruleSlack = time.Hour

// Except in tests.
var (
	rulePage      = 5_000   // model calls that are read and judged at a time
	maxRuleBlocks = 200_000 // tool calls in one read
)

// toolRule is LeverToolRule.
type toolRule struct {
	Rule    string           `json:"rule"`
	Outcome toolrule.Outcome `json:"outcome"`

	set    *toolrule.Set
	kind   permission.Kind
	server string // that the rule names
	known  map[agentTool]judgement
}

// agentTool is a tool as a model asks an agent of a type for it.
type agentTool struct{ agentType, tool string }

type judgement struct {
	about   bool // the call is of the rule's kind
	verdict ruleVerdict
	reason  models.WhatIfReason // of ruleUnclear
}

// ruleVerdict is what a rule says about a tool call.
type ruleVerdict int

const (
	ruleSilent ruleVerdict = iota
	ruleMatches
	ruleUnclear // not evaluable
)

func (*toolRule) ID() string { return LeverToolRule }
func (t *toolRule) Level() contextledger.Level {
	if t.readsInput() {
		return contextledger.LevelPayload
	}
	return contextledger.LevelLedger
}

func (t *toolRule) apply(_ context.Context, _ *gorm.DB, s *whatIfScope, out *models.WhatIfLever) error {
	s.rules = append(s.rules, &ruleRun{toolRule: t, out: out, unclear: map[models.WhatIfReason]int64{}, found: map[models.SessionKey]*models.WhatIfMatchedSession{}})
	return nil
}

// prepare checks the parameters.
func (t *toolRule) prepare() error {
	if t.Outcome != toolrule.Deny && t.Outcome != toolrule.Ask {
		return errors.New("outcome must be deny or ask")
	}
	parsed, err := permission.Parse(t.Rule)
	if err != nil {
		return err
	}
	t.kind, t.server, t.known = parsed.Kind, parsed.Server, map[agentTool]judgement{}
	t.set, err = toolrule.NewSet([]toolrule.Rule{{ID: "rule", Rule: t.Rule, Outcome: t.Outcome}})
	return err
}

// judge says whether a tool belongs to an MCP server, or can call one that does, and
// what a rule about MCP tools says about a call of it. It is what the hook on a
// developer's machine would have said, or ruleUnclear.
func (t *toolRule) judge(agentType, tool string) judgement {
	asked := agentTool{agentType, tool}
	j, ok := t.known[asked]
	if !ok {
		j = t.judgeName(agentType, tool)
		if len(t.known) < 10_000 { // models can make names up
			t.known[asked] = j
		}
	}
	return j
}

func (t *toolRule) judgeName(agentType, tool string) judgement {
	agent, unknown := hookOf(agentType), unknownAgent(agentType)
	switch own := ownName(tool); {
	case unknown && (toolcall.RunsTools(toolcall.Codex, own) || toolcall.CallsMCP(toolcall.GrokBuild, own)):
		return judgement{about: true, verdict: ruleUnclear, reason: models.WhatIfAgentUnknown}
	case toolcall.RunsTools(agent, own):
		return judgement{about: true, verdict: ruleUnclear, reason: models.WhatIfCallsInside}
	case toolcall.CallsMCP(agent, own):
		return judgement{about: true, verdict: ruleUnclear, reason: models.WhatIfInputNotCaptured}
	}
	var calls [][2]string
	hooked, reason := false, models.WhatIfNoHook
	if unknown {
		reason = models.WhatIfAgentUnknown
	}
	switch rest, ok := strings.CutPrefix(tool, "mcp__"); {
	case agent == toolcall.GrokBuild && strings.Contains(tool, "__"): // server__tool, also for a server mcp
		hooked, calls = true, splits(tool, "__")
	case ok:
		// Claude Code and Codex name them so, and it counts as theirs without a type. Of
		// another agent no hook sees it.
		// Codex sends the server as a namespace: mcp__server/tool. Its hook gets
		// mcp__server__tool.
		hooked, calls = agent != "" || unknown, splits(strings.Replace(rest, "/", "__", 1), "__")
	case toolcall.ReadsResources(tool): // of the server that its input names, which the ledger does not have
		calls, reason = [][2]string{{t.server, tool}}, models.WhatIfInputNotCaptured
	default:
		// Another agent's name for it, or a server that the vendor connects to, whose
		// calls no hook sees.
		calls = slices.Concat(splits(tool, "__"), splits(tool, "/"))
		if rest, ok := strings.CutPrefix(tool, "mcp_"); ok {
			calls = append(calls, splits(rest, "_")...)
		}
	}
	verdict := ruleSilent
	for _, c := range calls {
		d := t.set.Evaluate(toolrule.Call{Kind: permission.MCP, Server: c[0], Tool: c[1]})
		switch {
		case d.Outcome == t.Outcome && hooked:
			verdict = ruleMatches // of several servers that it can be, one is enough for the hook
		case verdict == ruleSilent && (d.Outcome == t.Outcome || d.Gap != ""):
			verdict = ruleUnclear
		}
	}
	out := judgement{about: verdict != ruleSilent || contextledger.MCPServer(tool) != "" || toolcall.ReadsResources(tool), verdict: verdict}
	if verdict == ruleUnclear {
		out.reason = reason
	}
	return out
}

// ownName is a tool's name without the namespace that Codex has for its own tools.
func ownName(tool string) string { return strings.TrimPrefix(tool, "functions/") }

// splits are the servers and tools that name can stand for: the separator can also
// be a part of either.
func splits(name, separator string) (out [][2]string) {
	for i := 1; i+len(separator) < len(name); i++ {
		if name[i:i+len(separator)] == separator {
			out = append(out, [2]string{name[:i], name[i+len(separator):]})
		}
	}
	return out
}

// ruleRun is a rule and what it found so far.
type ruleRun struct {
	*toolRule
	out     *models.WhatIfLever
	matches models.WhatIfMatches
	unclear map[models.WhatIfReason]int64
	found   map[models.SessionKey]*models.WhatIfMatchedSession
	listed  []models.SessionKey // those of found that the result has
}

func (r *ruleRun) add(key models.SessionKey, record *models.LLMChatRecord, tool *askedTool) {
	j, ok := tool.verdicts[r]
	if !ok {
		j = r.judge(tool.agent, tool.name)
	}
	if j.about {
		r.matches.ToolCalls++
	}
	if j.verdict == ruleSilent {
		return
	}
	s := r.found[key]
	if s == nil {
		s = &models.WhatIfMatchedSession{}
		r.found[key] = s
	}
	if j.verdict == ruleMatches {
		r.matches.Matched++
		s.Matched++
	} else {
		r.matches.NotEvaluable++
		r.unclear[j.reason]++
		s.NotEvaluable++
	}
	at := record.TimeStamp.UTC()
	if len(s.Calls) == maxWhatIfItems && !at.After(s.Calls[maxWhatIfItems-1].At) {
		return
	}
	// The newest, newest first. Mostly they come in that order.
	s.Calls = append(s.Calls, models.WhatIfMatchedCall{RecordID: record.ID, At: at, Tool: tool.name, NotEvaluable: j.verdict == ruleUnclear})
	slices.SortStableFunc(s.Calls, func(a, b models.WhatIfMatchedCall) int { return b.At.Compare(a.At) })
	s.Calls = s.Calls[:min(len(s.Calls), maxWhatIfItems)]
}

// ruleScan reads the tool calls of a scope for its rules, newest first.
type ruleScan struct {
	ctx     context.Context
	db      *gorm.DB
	inputs  ToolInputs
	keys    map[int32]*contextledger.Key // of the ledger; nil if no rule reads inputs
	rules   []*ruleRun
	in      func(*models.LLMChatRecord) bool // whether a record is one of the scope's
	left    int                              // calls that can still be read
	checked int64
}

var errRowLimit = errors.New("too many calls")

// matchRules fills in the results of the rules.
func (s *whatIfScope) matchRules(ctx context.Context, db *gorm.DB, inputs ToolInputs) error {
	if len(s.rules) == 0 {
		return nil
	}
	days, err := retentionDays(ctx, db)
	if err != nil {
		return err
	}
	// The days before kept go at any moment, their blocks before their calls.
	kept := time.Now().UTC().AddDate(0, 0, -days).Truncate(24 * time.Hour)
	scan := &ruleScan{rules: s.rules, inputs: inputs, left: ruleLimits.calls}
	if slices.ContainsFunc(s.rules, func(r *ruleRun) bool { return r.readsInput() }) {
		if inputs == nil {
			return ErrNoToolInputs
		}
		if scan.keys, err = models.LedgerKeys(db); err != nil {
			return err
		}
	}
	limited, cancel := context.WithTimeout(ctx, ruleLimits.time)
	defer cancel()
	scan.ctx, scan.db = limited, db.WithContext(limited)
	read, count := scan.period, s.periodCalls
	if s.period == nil {
		read, count = scan.sessions, s.sessionCalls
	}
	calls, old, incomplete, err := count(db, kept)
	if err != nil {
		return err
	}
	switch err := read(s, kept); {
	case err == nil:
	case ctx.Err() != nil:
		return ctx.Err()
	case limited.Err() != nil:
		incomplete = append(incomplete, models.WhatIfTimeLimit)
	case errors.Is(err, errRowLimit):
		incomplete = append(incomplete, models.WhatIfRowLimit)
	default:
		return err
	}
	calls = max(calls, scan.checked) // the rollups can be a little behind
	if old && scan.checked < calls {
		incomplete = append(incomplete, models.WhatIfRawExpired)
	}
	return s.finishRules(db, calls, scan.checked, incomplete)
}

func (s *whatIfScope) finishRules(db *gorm.DB, calls, checked int64, incomplete []models.WhatIfReason) error {
	var listed []models.SessionKey // by all rules
	for _, r := range s.rules {
		if checked == 0 { // which is not the same as no matches
			r.out.Skipped = models.WhatIfNoCalls
			if len(incomplete) > 0 {
				r.out.Skipped = incomplete[len(incomplete)-1]
			}
			continue
		}
		m := r.matches
		m.Calls, m.CheckedCalls, m.Incomplete, m.SessionCount = calls, checked, incomplete, len(r.found)
		for reason, n := range r.unclear {
			m.Reasons = append(m.Reasons, models.WhatIfUnclear{Reason: reason, Calls: n})
		}
		slices.SortFunc(m.Reasons, func(a, b models.WhatIfUnclear) int {
			return cmp.Or(cmp.Compare(b.Calls, a.Calls), cmp.Compare(a.Reason, b.Reason))
		})
		keys := slices.SortedFunc(maps.Keys(r.found), func(a, b models.SessionKey) int {
			x, y := r.found[a], r.found[b]
			return cmp.Or(cmp.Compare(y.Matched, x.Matched), cmp.Compare(y.NotEvaluable, x.NotEvaluable), y.Calls[0].At.Compare(x.Calls[0].At),
				cmp.Compare(a.AppID, b.AppID), cmp.Compare(a.UserID, b.UserID), cmp.Compare(a.SessionID, b.SessionID))
		})
		r.listed = keys[:min(len(keys), maxWhatIfItems)]
		listed = append(listed, r.listed...)
		r.out.Matches = &m
	}
	ids, err := rollupIDs(db, listed)
	if err != nil {
		return err
	}
	for _, r := range s.rules {
		for _, key := range r.listed {
			one := *r.found[key]
			one.SessionRollupID = ids[key]
			r.out.Matches.Sessions = append(r.out.Matches.Sessions, one)
		}
	}
	return nil
}

// rollupIDs are the ids of the sessions that have a rollup.
func rollupIDs(db *gorm.DB, keys []models.SessionKey) (map[models.SessionKey]uint, error) {
	out := map[models.SessionKey]uint{}
	if len(keys) == 0 {
		return out, nil
	}
	var apps, users []uint
	var sessions []string
	for _, k := range keys {
		apps, users, sessions = append(apps, k.AppID), append(users, k.UserID), append(sessions, k.SessionID)
	}
	// Also those of other combinations of the three, which no key asks for.
	var rows []models.LedgerSessionRollup
	err := db.Select("id", "app_id", "user_id", "session_id").Where("app_id IN ? AND user_id IN ? AND session_id IN ?", apps, users, sessions).Find(&rows).Error
	for i := range rows {
		out[sessionOf(&rows[i])] = rows[i].ID
	}
	return out, err
}

// periodCalls are the calls of the period in all currencies. old says that some are
// from before kept.
func (s *whatIfScope) periodCalls(db *gorm.DB, kept time.Time) (calls int64, old bool, _ []models.WhatIfReason, err error) {
	sum := func(f TotalsFilter) (n int64, err error) {
		return n, f.days(db).Select("COALESCE(SUM(calls), 0)").Scan(&n).Error
	}
	if calls, err = sum(*s.period); err != nil || !s.period.From.Before(kept) {
		return calls, false, nil, err
	}
	before := *s.period
	if before.To.After(kept) {
		before.To = kept
	}
	n, err := sum(before)
	return calls, n > 0, nil, err
}

func (s *whatIfScope) sessionCalls(db *gorm.DB, kept time.Time) (calls int64, old bool, incomplete []models.WhatIfReason, err error) {
	for i := range s.chosen {
		one := &s.chosen[i]
		var n int64
		if err := requestOf(sessionOf(one)).Records(db).Count(&n).Error; err != nil {
			return 0, false, nil, err
		}
		calls += n
		old = old || one.RawExpiredOn != nil || one.StartedAt.Before(kept)
	}
	if s.gone {
		incomplete = append(incomplete, models.WhatIfSessionGone)
	}
	return calls, old, incomplete, nil
}

func sessionOf(r *models.LedgerSessionRollup) models.SessionKey {
	return models.SessionKey{AppID: r.AppID, UserID: r.UserID, SessionID: r.SessionID}
}

func (c *ruleScan) sessions(s *whatIfScope, kept time.Time) error {
	c.in = func(*models.LLMChatRecord) bool { return true }
	for i := range s.chosen {
		if err := c.read(ofSession(c.db, requestOf(sessionOf(&s.chosen[i]))).Where("called_at >= ?", kept), "called_at", "call_id"); err != nil {
			return err
		}
	}
	return nil
}

func (c *ruleScan) period(s *whatIfScope, kept time.Time) error {
	f := s.period
	c.in = func(r *models.LLMChatRecord) bool {
		return !r.TimeStamp.Before(f.From) && r.TimeStamp.Before(f.To) &&
			(f.ProjectID == nil || valueOf(r.ProjectID) == *f.ProjectID) && (f.AgentType == nil || agentTypeOf(r) == *f.AgentType)
	}
	from, to := f.From.Add(-ruleSlack), f.To
	if from.Before(kept) {
		from = kept
	}
	if soon := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 2); to.After(soon) {
		to = soon
	}
	// A day at a time, which is a partition on Postgres, and by id in it: there is an
	// index for that order and none for the time. An id says when its call was, but
	// nothing depends on that.
	for from.Before(to) {
		start := to.Add(-1).Truncate(24 * time.Hour)
		if start.Before(from) {
			start = from
		}
		if err := c.read(f.ledgerCalls(c.db).Where("called_at >= ? AND called_at < ?", start, to), "call_id", "called_at"); err != nil {
			return err
		}
		to = start
	}
	return nil
}

// ledgerCalls leaves out calls that no chat record of the filter's project and agent
// type belongs to, so that they don't count for the limit. Some that it keeps are not of
// the filter either: what a client declares can name a type in several ways. All calls of
// a request stay, as pairs needs them.
func (f *TotalsFilter) ledgerCalls(db *gorm.DB) *gorm.DB {
	var of []string
	var args []any
	if f.ProjectID != nil {
		of, args = append(of, "COALESCE(r.project_id, 0) = ?"), append(args, *f.ProjectID)
	}
	if f.AgentType != nil && *f.AgentType != "" {
		of, args = append(of, "(r.agent_type_id = ? OR r.agent_type_source = ?)"), append(args, *f.AgentType, authidentity.AgentTypeDeclared)
	}
	if len(of) == 0 {
		return db
	}
	return db.Where("EXISTS (SELECT 1 FROM llm_chat_records r WHERE r.request_id = ledger_calls.request_id AND r.app_id = ledger_calls.app_id AND r.llm_id = ledger_calls.llm_id AND "+
		strings.Join(of, " AND ")+")", args...)
}

// callColumns are those of a LedgerCall that the rules need.
var callColumns = []string{"call_id", "called_at", "request_id", "app_id", "user_id", "session_id", "llm_id",
	"key_id", "uncached_tokens", "cache_read_tokens", "cache_write_tokens", "output_tokens"}

// read gives the rules the tool calls of the model calls that q selects, a page at a
// time. by are the columns of the primary key, in the order to read in, last first.
func (c *ruleScan) read(q *gorm.DB, by ...string) error {
	q = q.Select(callColumns).Order(by[0] + " DESC, " + by[1] + " DESC").Session(&gorm.Session{})
	for page := q; ; {
		var calls []models.LedgerCall
		size := min(rulePage, c.left+1)
		if err := page.Limit(size).Find(&calls).Error; err != nil || len(calls) == 0 {
			return err
		}
		more, over := len(calls) == size, len(calls) > c.left
		calls = calls[:min(len(calls), c.left)]
		c.left -= len(calls)
		if len(calls) > 0 {
			if err := c.judgeCalls(calls); err != nil {
				return err
			}
		}
		if over {
			return errRowLimit
		}
		if !more {
			return nil
		}
		last := &calls[len(calls)-1]
		key := map[string]any{"call_id": last.CallID, "called_at": last.CalledAt.UTC()}
		// With the space, gorm does not take the bytes of an id for a list.
		page = q.Where("("+by[0]+", "+by[1]+") < ( ?, ?)", key[by[0]], key[by[1]])
	}
}

// judgeCalls counts calls, and gives the rules the tool calls that they asked for.
func (c *ruleScan) judgeCalls(calls []models.LedgerCall) error {
	asked, err := c.asked(calls)
	if err != nil {
		return err
	}
	records, err := c.records(calls)
	if err != nil {
		return err
	}
	others, err := c.siblings(calls)
	if err != nil {
		return err
	}
	// A record can belong to one of the others, which are not counted here.
	all := slices.Concat(calls, others)
	counts, err := c.first(all[:len(calls)])
	if err != nil {
		return err
	}
	callOf := pairs(all, records)
	mine := records[:0]
	var tools []*askedTool
	for _, r := range records {
		of := callOf[r]
		if !counts[of] || !c.in(r) {
			continue
		}
		mine = append(mine, r)
		span, _ := hex.DecodeString(r.TraceSpanID)
		for _, tool := range asked[rowOf(of.CallID, of.CalledAt)] {
			tool.call, tool.agent, tool.span = of, agentTypeOf(r), span
			tools = append(tools, tool)
		}
	}
	if c.keys != nil {
		if err := c.judgeInputs(tools); err != nil {
			return err
		}
	}
	for _, r := range mine {
		of := callOf[r]
		c.checked++
		key := models.SessionKey{AppID: of.AppID, UserID: of.UserID, SessionID: of.SessionID}
		for _, tool := range asked[rowOf(of.CallID, of.CalledAt)] {
			for _, rule := range c.rules {
				rule.add(key, r, tool)
			}
		}
	}
	return nil
}

// callRow is the primary key of a call.
type callRow struct {
	id string
	at int64
}

func rowOf(id []byte, at time.Time) callRow { return callRow{string(id), at.UnixMicro()} }

// first are those of calls that count: of several with one id in a session, the first,
// as for models.CoveredLedgerCalls.
func (c *ruleScan) first(calls []models.LedgerCall) (map[*models.LedgerCall]bool, error) {
	type id struct {
		session models.SessionKey
		call    string
	}
	idOf := func(r *models.LedgerCall) id {
		return id{models.SessionKey{AppID: r.AppID, UserID: r.UserID, SessionID: r.SessionID}, string(r.CallID)}
	}
	firsts, out := map[id]time.Time{}, map[*models.LedgerCall]bool{}
	_, to := span(calls)
	var rows []models.LedgerCall
	// All ids at once, as each query has to look at every day before to.
	if err := c.db.Select("call_id", "called_at", "app_id", "user_id", "session_id").Where("call_id IN ? AND called_at <= ?", callIDs(calls), to).
		Limit(maxRuleBlocks).Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == maxRuleBlocks {
		return nil, errRowLimit
	}
	for i := range rows {
		if at, ok := firsts[idOf(&rows[i])]; !ok || rows[i].CalledAt.Before(at) {
			firsts[idOf(&rows[i])] = rows[i].CalledAt
		}
	}
	for i := range calls {
		out[&calls[i]] = calls[i].CalledAt.Equal(firsts[idOf(&calls[i])])
	}
	return out, nil
}

// span is the time from the first to the last of calls.
func span(calls []models.LedgerCall) (from, to time.Time) {
	from, to = calls[0].CalledAt, calls[0].CalledAt
	for i := range calls {
		if at := calls[i].CalledAt; at.Before(from) {
			from = at
		} else if at.After(to) {
			to = at
		}
	}
	return from, to
}

// siblings are the other calls of the requests of calls: failover makes several.
func (c *ruleScan) siblings(calls []models.LedgerCall) (out []models.LedgerCall, err error) {
	here := map[callRow]bool{}
	for i := range calls {
		here[rowOf(calls[i].CallID, calls[i].CalledAt)] = true
	}
	from, to := span(calls)
	for some := range slices.Chunk(requestIDs(calls), 500) {
		var rows []models.LedgerCall
		if err := c.db.Select(callColumns).Where("request_id IN ? AND called_at >= ? AND called_at <= ?", some, from.Add(-ruleSlack), to.Add(ruleSlack)).
			Limit(maxRuleBlocks).Find(&rows).Error; err != nil {
			return nil, err
		}
		if len(rows) == maxRuleBlocks {
			return nil, errRowLimit
		}
		out = append(out, slices.DeleteFunc(rows, func(r models.LedgerCall) bool { return here[rowOf(r.CallID, r.CalledAt)] })...)
	}
	return out, nil
}

func callIDs(calls []models.LedgerCall) [][]byte {
	ids := make([][]byte, len(calls))
	for i := range calls {
		ids[i] = calls[i].CallID
	}
	return ids
}

// requestIDs are the ids of the requests of calls, each once.
func requestIDs(calls []models.LedgerCall) (ids []string) {
	seen := map[string]bool{"": true}
	for i := range calls {
		if id := calls[i].RequestID; !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

// asked are the tools that each call's answer asked for.
func (c *ruleScan) asked(calls []models.LedgerCall) (map[callRow][]*askedTool, error) {
	var rows []models.LedgerBlock
	out := map[callRow][]*askedTool{}
	for some := range slices.Chunk(calls, 500) {
		from, to := span(some) // leaves out the partitions of other days
		if err := c.db.Select("call_id", "called_at", "name", "tool_ref").Where("call_id IN ? AND called_at >= ? AND called_at <= ? AND part = ? AND kind = ?", callIDs(some),
			from, to, contextledger.PartOutput, contextledger.KindToolCall).
			Order("call_id, ordinal").Limit(maxRuleBlocks).Find(&rows).Error; err != nil {
			return nil, err
		}
		if len(rows) == maxRuleBlocks {
			return nil, errRowLimit
		}
		for _, b := range rows {
			row := rowOf(b.CallID, b.CalledAt)
			out[row] = append(out[row], &askedTool{name: b.Name, ref: string(b.ToolRef)})
		}
		rows = nil
	}
	return out, nil
}

// records are the chat records of calls, oldest first, as pairs needs them.
func (c *ruleScan) records(calls []models.LedgerCall) (out []*models.LLMChatRecord, err error) {
	for some := range slices.Chunk(requestIDs(calls), 500) {
		var rows []*models.LLMChatRecord
		if err := c.db.Select("id", "request_id", "app_id", "llm_id", "time_stamp", "project_id", "agent_type_id", "agent_type_source", "trace_span_id",
			"prompt_tokens", "response_tokens", "cache_read_prompt_tokens", "cache_write_prompt_tokens").
			Where("request_id IN ?", some).Where(models.NotOwnCallSQL("")).Find(&rows).Error; err != nil {
			return nil, fmt.Errorf("reading chat records: %w", err)
		}
		out = append(out, rows...)
	}
	slices.SortFunc(out, func(a, b *models.LLMChatRecord) int {
		return cmp.Or(a.TimeStamp.Compare(b.TimeStamp), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}
