package ledger

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// Insights are what fixed rules find in the ledger of a session. They are
// computed from the same rows as its rollups and with them, so they are as
// final. A rule that fails leaves the session without its insights and nothing
// else.

const (
	// maxEvidence bounds the calls an insight names, the first ones.
	maxEvidence = 20
	// maxFindings bounds the insights of a rule on a session, those that waste
	// most.
	maxFindings = 50
	// ruleTime is how long a rule may take on a session.
	ruleTime = 10 * time.Second
)

// The rules. A change to what one finds is a new version of it.
const (
	RuleResentResult = "resent_tool_result"
	RuleLoop         = "tool_call_loop"
	RuleCacheMiss    = "cache_miss"
	RuleMCPTools     = "mcp_tool_definitions"
	RuleTopModel     = "top_model_small_turns"
)

type rule struct {
	name    string
	version int
	find    func(*judged) []finding
}

var rules = []rule{
	{RuleResentResult, 1, resentResults},
	{RuleLoop, 1, loops},
	{RuleCacheMiss, 2, cacheMisses},
	{RuleMCPTools, 1, mcpDefinitions},
	{RuleTopModel, 1, topModel},
}

// finding is an insight of a rule on a session.
type finding struct {
	key     string         // the same each time the rule finds it
	calls   int64          // all of them, evidence has the first maxEvidence
	details map[string]any // no content

	evidence        []uint // chat records
	tokens          int64  // wasted, as the costs are
	costs           []ToolResultCost
	firstAt, lastAt time.Time
}

// judged is a session for the rules.
type judged struct {
	sessionLedger
	turnIDs []string // by record
	// cheaper reports whether the vendor has a much cheaper model than the one with
	// this price.
	cheaper func(models.ModelPrice) bool
	until   time.Time
}

// errSlow is what check panics with.
var errSlow = errors.New("it took too long")

// check ends a rule that is out of time. Rules call it for each record.
func (s *judged) check() {
	if time.Now().After(s.until) {
		panic(errSlow)
	}
}

// judge applies the rules to a session with calls.
func judge(l sessionLedger, cheaper func(models.ModelPrice) bool, rules []rule) (out []models.LedgerInsight) {
	s := &judged{sessionLedger: l, cheaper: cheaper}
	for _, r := range rules {
		s.until = time.Now().Add(ruleTime)
		found, err := s.apply(r)
		if err != nil {
			reason := "error"
			if errors.Is(err, errSlow) {
				reason = "slow"
			}
			metrics.RecordLedgerRuleFailure(r.name, reason)
			logger.Errorf("Context ledger: a session of App %d has no insights of rule %s: %v", l.records[0].AppID, r.name, err)
			continue
		}
		out = append(out, found...)
	}
	return out
}

func (s *judged) apply(r rule) (out []models.LedgerInsight, err error) {
	err = errors.New("it panicked")
	safe.CallRedacted("context ledger rule "+r.name, func() {
		defer func() {
			if p := recover(); p == errSlow {
				err = errSlow
			} else if p != nil {
				panic(p)
			}
		}()
		if s.turnIDs == nil {
			s.turnIDs = s.turns(s.records)
		}
		found := r.find(s)
		slices.SortFunc(found, func(a, b finding) int { return cmp.Or(cmp.Compare(b.tokens, a.tokens), cmp.Compare(a.key, b.key)) })
		for _, f := range found[:min(len(found), maxFindings)] {
			out = append(out, f.insight(r))
		}
		err = nil
	})
	return out, err
}

func (f *finding) insight(r rule) models.LedgerInsight {
	sum := sha256.Sum256([]byte(f.key))
	out := models.LedgerInsight{Rule: r.name, RuleVersion: r.version, ScopeType: models.LedgerInsightSession, DedupeKey: hex.EncodeToString(sum[:16]),
		EvidenceCallIDs: []string{}, Details: map[string]any{"calls": f.calls}, WastedTokens: f.tokens, FirstCallAt: f.firstAt, LastCallAt: f.lastAt}
	for _, id := range f.evidence {
		out.EvidenceCallIDs = append(out.EvidenceCallIDs, strconv.FormatUint(uint64(id), 10))
	}
	for k, v := range f.details {
		out.Details[k] = v
	}
	// What it cost in several currencies cannot be told as one amount.
	costs := slices.DeleteFunc(slices.Clone(f.costs), func(c ToolResultCost) bool { return c.First+c.Carried == 0 })
	if len(costs) == 1 {
		out.Currency, out.WastedCostNanos = costs[0].Currency, costs[0].First+costs[0].Carried
	}
	return out
}

// call adds a call that the insight is about.
func (f *finding) call(r *models.LLMChatRecord) {
	at := moment(r.TimeStamp)
	if f.calls == 0 {
		f.firstAt = at
	}
	f.calls++
	f.lastAt = at
	if len(f.evidence) < maxEvidence {
		f.evidence = append(f.evidence, r.ID)
	}
}

// addCost adds a cost to those of its currency.
func addCost(costs []ToolResultCost, c ToolResultCost) []ToolResultCost {
	i := slices.IndexFunc(costs, func(have ToolResultCost) bool { return have.Currency == c.Currency })
	if i < 0 {
		return append(costs, c)
	}
	costs[i].First += c.First
	costs[i].Carried += c.Carried
	return costs
}

const (
	resentTokens = 5000
	resentCalls  = 10
)

// resentResults finds the tool results of resentTokens or more that resentCalls
// or more later calls sent again. What they came to in those calls is wasted.
func resentResults(s *judged) (out []finding) {
	big := false
	for _, c := range s.covered {
		big = big || slices.ContainsFunc(c.input, func(b *block) bool { return b.Kind == contextledger.KindToolResult && b.Tokens >= resentTokens })
	}
	if !big { // most sessions: what follows takes as long as the rollups
		return nil
	}
	for _, t := range s.toolResultsOf(nil, func() bool { s.check(); return true }) {
		if t.Tokens < resentTokens || t.CarriedCalls < resentCalls {
			continue
		}
		f := finding{key: fmt.Sprintf("%d/%d/%s/%x", t.key.fpVersion, t.key.keyID, t.key.thread, t.key.hash), calls: t.CarriedCalls, evidence: t.calls,
			tokens: t.CarriedTokens, firstAt: t.firstAt, lastAt: t.lastAt, details: map[string]any{"tool": t.Tool, "result_tokens": t.Tokens}}
		if t.CallID != 0 { // the first call sent it for the first time
			f.calls++
		}
		for _, c := range t.Costs {
			f.costs = addCost(f.costs, ToolResultCost{Currency: c.Currency, Carried: c.Carried})
		}
		out = append(out, f)
	}
	return out
}

const loopTimes = 3

// loops finds the tool calls that were made loopTimes or more in a turn with the
// same arguments and the same result, while nothing else came in between that
// the turn did not have yet: an edit between two builds makes them no loop. The
// calls that asked for it again are wasted.
func loops(s *judged) (out []finding) {
	type step struct{ call, result string } // fingerprints
	type place struct{ thread, turn string }
	type run struct {
		place
		step
		fresh int // new steps in the turn so far
	}
	type repeat struct {
		finding
		last  *call
		asked []*models.LLMChatRecord // the calls that asked again
	}
	type ref struct{ thread, id string }
	recordOf := map[*call]*models.LLMChatRecord{}
	for r, c := range s.of {
		recordOf[c] = r
	}
	asked := map[ref]string{} // fingerprints of tool calls, as last sent
	answered := map[ref]bool{}
	type sent struct{ thread, chain string }
	known := map[sent]bool{}
	seen := map[place]map[step]bool{}
	runs := map[run]*repeat{}
	var order []*repeat
	for n, r := range s.records {
		s.check()
		c := s.of[r]
		if c == nil {
			continue
		}
		for _, b := range c.input {
			id := ref{c.ThreadID, string(b.ToolRef)}
			if b.Kind == contextledger.KindToolCall && id.id != "" {
				asked[id] = string(b.Fingerprint)
			}
			if b.Kind != contextledger.KindToolResult {
				continue
			}
			// A request that is tried again has the results of the first try, and one
			// after a compaction those that were kept. Neither is a new result. Else
			// an id that comes again is another tool call's.
			content := sent{c.ThreadID, string(b.ChainHash)}
			again := known[content] || c.Delta != contextledger.DeltaAppend && answered[id]
			answered[id], known[content] = true, true
			if again || asked[id] == "" {
				continue
			}
			at, st := place{c.ThreadID, s.turnIDs[n]}, step{asked[id], string(b.Fingerprint)}
			if seen[at] == nil {
				seen[at] = map[step]bool{}
			}
			seen[at][st] = true
			k := run{at, st, len(seen[at])}
			f := runs[k]
			if f == nil {
				f = &repeat{finding: finding{key: fmt.Sprintf("%s/%s/%x", c.ThreadID, s.turnIDs[n], b.ChainHash), firstAt: moment(r.TimeStamp),
					details: map[string]any{"tool": b.tool, "turn_id": s.turnIDs[n], "sub_agent": c.ThreadID != ""}}}
				runs[k], order = f, append(order, f)
			}
			if f.last == c { // several at once
				continue
			}
			f.last = c
			f.calls++
			f.lastAt = moment(r.TimeStamp)
			if len(f.evidence) < maxEvidence {
				f.evidence = append(f.evidence, r.ID)
			}
			if asker := recordOf[c.parent]; asker != nil && f.calls > 1 {
				f.asked = append(f.asked, asker)
			}
		}
		for _, b := range c.output {
			if id := (ref{c.ThreadID, string(b.ToolRef)}); b.Kind == contextledger.KindToolCall && id.id != "" {
				asked[id] = string(b.Fingerprint)
			}
		}
	}
	counted := map[*models.LLMChatRecord]bool{} // a call is wasted once
	for _, f := range order {
		if f.calls < loopTimes {
			continue
		}
		for _, r := range f.asked {
			if counted[r] {
				continue
			}
			counted[r] = true
			c := s.of[r]
			f.tokens += c.UncachedTokens + c.CacheReadTokens + c.CacheWriteTokens + c.OutputTokens
			f.costs = addCost(f.costs, ToolResultCost{Currency: currencyOf(r), First: nanos(r.Cost)})
		}
		out = append(out, f.finding)
	}
	return out
}

// writeInsights replaces the stored insights of sessions of one App and user
// whose rollups were written at now. It is a transaction of its own: when it
// fails, the rollups stay, and the insights are those of the time before until
// the session is computed again.
func (r *roller) writeInsights(ctx context.Context, sessions []rolled, now time.Time) {
	for _, d := range sessions {
		err := guarded(func() error {
			db := r.db.WithContext(ctx)
			if len(d.insights) == 0 { // most sessions
				if some, err := hasInsights(db, d.replaces); err != nil || !some {
					return err
				}
			}
			return db.Transaction(func(tx *gorm.DB) error { return writeInsights(tx, d, now) })
		})
		if err != nil && ctx.Err() == nil {
			metrics.RecordLedgerRuleFailure("all", "store")
			logger.Errorf("Context ledger: insights of a session of App %d not updated: %v", d.request.AppID, err)
		}
	}
}

// hasInsights reports whether there are insights on a session.
func hasInsights(db *gorm.DB, session uint) (bool, error) {
	var found []int
	if session == 0 {
		return false, nil
	}
	err := insightsOn(db.Model(&models.LedgerInsight{}), session).Select("1").Limit(1).Scan(&found).Error
	return len(found) > 0, err
}

func writeInsights(tx *gorm.DB, d rolled, now time.Time) error {
	if err := lockUser(tx, d.request.AppID, d.request.UserID); err != nil {
		return err
	}
	stored, err := storedSession(tx, d.request)
	if err != nil || stored == nil || !stored.UpdatedAt.Equal(now) { // written again meanwhile
		return err
	}
	scope := strconv.FormatUint(uint64(stored.ID), 10)
	ids := []uint{0}
	for _, row := range d.insights {
		row.ScopeID, row.AppID, row.ProjectID, row.AgentType = scope, &stored.AppID, stored.ProjectID, stored.AgentType
		if stored.UserID != 0 {
			row.UserID = &stored.UserID
		}
		row.CreatedAt, row.UpdatedAt = now, now
		err := tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "rule"}, {Name: "rule_version"}, {Name: "scope_type"}, {Name: "scope_id"}, {Name: "dedupe_key"}},
			DoUpdates: clause.AssignmentColumns([]string{"app_id", "user_id", "project_id", "agent_type", "evidence_call_ids", "details",
				"wasted_tokens", "wasted_cost_nanos", "currency", "first_call_at", "last_call_at", "updated_at"}),
		}, clause.Returning{Columns: []clause.Column{{Name: "id"}}}).Create(&row).Error
		if err != nil {
			return err
		}
		ids = append(ids, row.ID)
	}
	return insightsOn(tx, stored.ID).Where("id NOT IN ?", ids).Delete(&models.LedgerInsight{}).Error
}

// insightsOn selects the insights on a session. The index starts with the rule
// and its version.
func insightsOn(db *gorm.DB, session uint) *gorm.DB {
	var names []string
	var versions []int
	for _, r := range rules {
		names = append(names, r.name)
		for v := len(versions) + 1; v <= r.version; v++ {
			versions = append(versions, v)
		}
	}
	return db.Where("rule IN ? AND rule_version IN ? AND scope_type = ? AND scope_id = ?", names, versions, models.LedgerInsightSession, strconv.FormatUint(uint64(session), 10))
}

// InsightFilter selects insights. AppID and the others are those of the session,
// as in TotalsFilter, and the days those of an insight's last call.
type InsightFilter struct {
	TotalsFilter
	Rule string // "" for all
}

// ValidRule reports whether there is a rule of that name.
func ValidRule(name string) bool {
	return slices.ContainsFunc(rules, func(r rule) bool { return r.name == name })
}

// SessionInsight is an insight and the session it is on.
type SessionInsight struct {
	models.LedgerInsight
	Session models.LedgerSessionRollup
}

// InsightTotal is what the insights of a rule come to in one currency, which is
// "" for those without a cost in one.
type InsightTotal struct {
	Rule, Currency                          string
	Insights, WastedTokens, WastedCostNanos int64
}

// isID is the condition for an id, 0 for none. Only that for another one can use
// an index.
func isID(column string, id uint) string {
	if id == 0 {
		return "COALESCE(" + column + ", 0) = ?"
	}
	return column + " = ?"
}

func (f InsightFilter) rows(db *gorm.DB) *gorm.DB {
	q := db.Model(&models.LedgerInsight{}).Where("scope_type = ? AND last_call_at >= ? AND last_call_at < ?", models.LedgerInsightSession, f.From, f.To)
	for column, id := range map[string]*uint{"app_id": f.AppID, "project_id": f.ProjectID, "user_id": f.UserID} {
		if id != nil {
			q = q.Where(isID(column, *id), *id)
		}
	}
	if f.TeamID != nil {
		q = q.Where("scope_id IN (?)", db.Model(&models.LedgerSessionRollup{}).Select("CAST(id AS VARCHAR(64))").
			Where(isID("team_id", *f.TeamID), *f.TeamID).Where("started_at < ?", f.To))
	}
	if f.AgentType != nil {
		q = q.Where("agent_type = ?", *f.AgentType)
	}
	if f.Rule != "" {
		q = q.Where("rule = ?", f.Rule)
	}
	return q
}

// ReadInsights returns a page of the insights of all sessions, the latest first,
// and what all of them come to.
func ReadInsights(ctx context.Context, db *gorm.DB, f InsightFilter, offset, limit int) (page []SessionInsight, totals []InsightTotal, err error) {
	db = db.WithContext(ctx)
	if err := f.rows(db).Select("rule, currency, COUNT(*) AS insights, SUM(wasted_tokens) AS wasted_tokens, SUM(wasted_cost_nanos) AS wasted_cost_nanos").
		Group("rule, currency").Order("rule, currency").Scan(&totals).Error; err != nil {
		return nil, nil, err
	}
	var found []models.LedgerInsight
	if err := f.rows(db).Order("last_call_at DESC, id DESC").Offset(offset).Limit(limit).Find(&found).Error; err != nil || len(found) == 0 {
		return nil, totals, err
	}
	var ids []uint
	for _, i := range found {
		id, err := strconv.ParseUint(i.ScopeID, 10, 64)
		if err != nil {
			return nil, nil, fmt.Errorf("the scope of insight %d: %w", i.ID, err)
		}
		ids = append(ids, uint(id))
	}
	var sessions []models.LedgerSessionRollup
	if err := db.Omit("usage").Where("id IN ?", ids).Find(&sessions).Error; err != nil {
		return nil, nil, err
	}
	for n, i := range found {
		if at := slices.IndexFunc(sessions, func(s models.LedgerSessionRollup) bool { return s.ID == ids[n] }); at >= 0 { // else it was pruned meanwhile
			page = append(page, SessionInsight{i, sessions[at]})
		}
	}
	return page, totals, nil
}

// ReadSessionInsights returns the insights of a session, those that waste most
// first. There are few (maxFindings).
func ReadSessionInsights(ctx context.Context, db *gorm.DB, key models.SessionKey) (out []models.LedgerInsight, err error) {
	db = db.WithContext(ctx)
	stored, err := storedSession(db, requestOf(key))
	if err != nil || stored == nil {
		return nil, err
	}
	err = insightsOn(db, stored.ID).Order("wasted_tokens DESC, id").Find(&out).Error
	return out, err
}
