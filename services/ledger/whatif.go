package ledger

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// What recorded calls would have cost with something changed. It is calculated
// from the ledger alone, with a database and nothing else: no model or tool is
// called. It can take minutes, so it is for a background job.

// MaxWhatIfDays is the longest period of a what-if run.
const MaxWhatIfDays = 90

const (
	maxWhatIfSessions = 20
	maxWhatIfLevers   = 10
	maxWhatIfItems    = 50
	maxWhatIfParam    = 255 // characters, as many as a model has in the ledger
)

// ErrInvalidWhatIf is wrapped by what CheckWhatIf returns.
var ErrInvalidWhatIf = errors.New("invalid what-if run")

// The levers of a what-if run.
const (
	// LeverTruncate cuts tool results longer than the parameter max_tokens. What
	// the agent does without the rest is not known.
	LeverTruncate = "truncate_tool_results"
	// LeverUnusedMCP leaves out the definitions of MCP tools that no call in the
	// scope used: single tools when all its sessions have their raw rows, else
	// whole servers.
	LeverUnusedMCP = "unused_mcp_tools"
	// LeverRouting sends the calls of the model from to to_model of to_vendor, at
	// its list price and with the same tokens.
	LeverRouting = "model_routing"
	// LeverCacheLifetime gives all cache writes a lifetime of 5 or 60 minutes.
	LeverCacheLifetime = "cache_lifetime"
	// LeverBudget stops the calls of a UTC day or month once they cost amount.
	LeverBudget      = "budget"
	LeverCompression = "compression"
	// LeverToolRule finds the tool calls that a rule of a policy matches. rule is
	// in the grammar of package permission, and outcome is deny or ask. It has
	// WhatIfLever.Matches and no figures: what an agent does instead is not known.
	// Rules about commands and files need captured content (ReadsContent).
	LeverToolRule = "tool_rule"
)

// lever is a change to recorded calls.
type lever interface {
	contextledger.Lever
	// apply fills in out, or has eachRaw do it. One for LevelLedger gets a scope
	// with sessions.
	apply(ctx context.Context, db *gorm.DB, s *whatIfScope, out *models.WhatIfLever) error
}

func leverOf(id string, params map[string]any) (lever, error) {
	var l lever
	var err error
	switch id {
	case LeverTruncate:
		t := truncate{}
		err = readParams(params, &t)
		if err == nil && (t.MaxTokens < 100 || t.MaxTokens > 1_000_000) {
			err = errors.New("max_tokens must be from 100 to 1000000")
		}
		l = t
	case LeverUnusedMCP:
		err = readParams(params, &struct{}{})
		l = unusedMCP{}
	case LeverRouting:
		m := routing{}
		err = readParams(params, &m)
		if err == nil && (m.From == "" || m.ToModel == "" || m.ToVendor == "") {
			err = errors.New("from, to_vendor and to_model are required")
		}
		l = m
	case LeverCacheLifetime:
		c := cacheLifetime{}
		err = readParams(params, &c)
		if err == nil && c.Minutes != 5 && c.Minutes != 60 {
			err = errors.New("minutes must be 5 or 60")
		}
		l = c
	case LeverBudget:
		b := budget{}
		err = readParams(params, &b)
		if err == nil && !(b.Amount > 0 && b.Amount <= 1e9) {
			err = errors.New("amount must be over 0")
		} else if err == nil && b.Per != "day" && b.Per != "month" {
			err = errors.New("per must be day or month")
		}
		l = b
	case LeverCompression:
		err = readParams(params, &struct{}{})
		l = compression{}
	case LeverToolRule:
		t := &toolRule{}
		if err = readParams(params, t); err == nil {
			err = t.prepare()
		}
		l = t
	default:
		return nil, fmt.Errorf("%w: no lever %q", ErrInvalidWhatIf, id)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalidWhatIf, id, err)
	}
	return l, nil
}

func readParams(params map[string]any, to any) error {
	if len(params) == 0 {
		return nil
	}
	// Not in what is decoded: params are stored as they came, and two keys can
	// differ in case alone.
	for key, v := range params {
		if s, ok := v.(string); ok && utf8.RuneCountInString(s) > maxWhatIfParam {
			return fmt.Errorf("%.50q has more than %d characters", key, maxWhatIfParam)
		}
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(to)
}

// CheckWhatIf reports what is wrong with a scope and levers. It does not look at
// the database, or at who asks.
func CheckWhatIf(scope models.WhatIfScope, levers []models.WhatIfLever) error {
	invalid := func(why string) error { return fmt.Errorf("%w: %s", ErrInvalidWhatIf, why) }
	if ids := scope.SessionRollupIDs; len(ids) > 0 {
		if scope.ProjectID != nil || scope.AgentType != "" || scope.From != nil || scope.To != nil {
			return invalid("the scope is either sessions or a period")
		}
		if len(ids) > maxWhatIfSessions {
			return invalid(fmt.Sprintf("at most %d sessions", maxWhatIfSessions))
		}
		if len(slices.Compact(slices.Sorted(slices.Values(ids)))) < len(ids) {
			return invalid("a session is named twice")
		}
	} else {
		if scope.From == nil || scope.To == nil {
			return invalid("the scope needs sessions or a period")
		}
		day := func(t time.Time) bool { return t.Equal(t.UTC().Truncate(24 * time.Hour)) }
		if !day(*scope.From) || !day(*scope.To) || !scope.From.Before(*scope.To) || scope.To.Sub(*scope.From) > MaxWhatIfDays*24*time.Hour {
			return invalid(fmt.Sprintf("the period is 1 to %d whole UTC days", MaxWhatIfDays))
		}
	}
	if len(levers) == 0 || len(levers) > maxWhatIfLevers {
		return invalid(fmt.Sprintf("a run has 1 to %d levers", maxWhatIfLevers))
	}
	for _, asked := range levers {
		l, err := leverOf(asked.ID, asked.Params)
		if err != nil {
			return err
		}
		if b, ok := l.(budget); ok && b.Per == "month" && scope.From != nil && scope.From.UTC().Day() != 1 {
			return invalid("a monthly budget needs a period that starts on the first of a month")
		}
	}
	return nil
}

// RunWhatIf calculates a run from its scope and the ids and parameters of its
// levers, and fills in the rest of them, its baseline, currency and prices. It
// stores nothing.
func RunWhatIf(ctx context.Context, db *gorm.DB, run *models.WhatIfResult, inputs ToolInputs) error {
	if err := CheckWhatIf(run.Scope, run.Levers); err != nil {
		return err
	}
	db = db.WithContext(ctx)
	load := loadPeriod
	if len(run.Scope.SessionRollupIDs) > 0 {
		load = loadSessions
	}
	s, err := load(db, run.Scope)
	if err != nil {
		return err
	}
	levers := make([]models.WhatIfLever, len(run.Levers))
	for i, asked := range run.Levers {
		l, err := leverOf(asked.ID, asked.Params)
		if err != nil {
			return err
		}
		out := &levers[i]
		*out = models.WhatIfLever{ID: asked.ID, Params: asked.Params, Level: l.Level()}
		_, isRule := l.(*toolRule) // it has nothing to do with costs and coverage
		switch {
		case isRule:
			if err := l.apply(ctx, db, s, out); err != nil {
				return fmt.Errorf("%s: %w", asked.ID, err)
			}
		case l.Level() == contextledger.LevelLedger && s.sessions == nil:
			out.Skipped = models.WhatIfNeedsSessions
		case s.baseline.CoveredCalls == 0:
			out.Skipped = models.WhatIfNoCalls
		default:
			if err := l.apply(ctx, db, s, out); err != nil {
				return fmt.Errorf("%s: %w", asked.ID, err)
			}
		}
	}
	if err := s.readRaw(ctx, db); err != nil {
		return err
	}
	if err := s.matchRules(ctx, db, inputs); err != nil {
		return fmt.Errorf("%s: %w", LeverToolRule, err)
	}
	run.Levers, run.Baseline, run.Currency = levers, s.baseline, s.currency
	run.Prices = slices.SortedFunc(maps.Values(s.prices), func(a, b models.ModelPrice) int { return cmp.Compare(a.ID, b.ID) })
	return nil
}

// whatIfScope is what the rollups have of the calls of a run. All are in one
// currency.
type whatIfScope struct {
	sessions []models.LedgerSessionRollup // nil for a period
	period   *TotalsFilter                // nil for sessions
	currency string
	usage    []models.LedgerUsage
	baseline models.WhatIfTotals
	// elsewhere are the tools and MCP servers called in what was left out because
	// of its currency.
	elsewhere   map[string]bool
	otherModels map[string]bool            // those of what was left out like that
	recorded    map[string]cacheWrites     // by model, see hourWrites
	prices      map[uint]models.ModelPrice // those that divided a cost
	raw         []rawLever
	rules       []*ruleRun
	// chosen are the sessions of the scope in every currency, and gone says that
	// some have no rollup any more.
	chosen []models.LedgerSessionRollup
	gone   bool
}

// rawLever is what a lever does with the raw ledgers of the sessions. All levers
// of a run get them from one read.
type rawLever struct {
	each func(sessionLedger)
	done func(baseline models.WhatIfTotals) // what the calls took that each had
}

// eachRaw has each called with the raw ledger of each session, and then done.
func (s *whatIfScope) eachRaw(each func(sessionLedger), done func(baseline models.WhatIfTotals)) {
	s.raw = append(s.raw, rawLever{each, done})
}

func newWhatIfScope(currencies map[string]int64) *whatIfScope {
	s := &whatIfScope{prices: map[uint]models.ModelPrice{}, otherModels: map[string]bool{}, recorded: map[string]cacheWrites{}}
	for _, c := range slices.Sorted(maps.Keys(currencies)) {
		if s.currency == "" || currencies[c] > currencies[s.currency] {
			s.currency = c
		}
	}
	return s
}

func loadSessions(db *gorm.DB, scope models.WhatIfScope) (*whatIfScope, error) {
	var found []models.LedgerSessionRollup
	if err := db.Where("id IN ?", scope.SessionRollupIDs).Find(&found).Error; err != nil {
		return nil, err
	}
	currencies := map[string]int64{}
	for _, f := range found {
		if f.Currency != "" {
			currencies[f.Currency] += f.CoveredCalls
		}
	}
	s := newWhatIfScope(currencies)
	s.sessions = []models.LedgerSessionRollup{}
	s.chosen, s.gone = found, len(found) < len(scope.SessionRollupIDs)
	var others []models.LedgerUsage
	for _, id := range scope.SessionRollupIDs {
		i := slices.IndexFunc(found, func(f models.LedgerSessionRollup) bool { return f.ID == id })
		switch {
		case i < 0:
			s.baseline.LeftOut = append(s.baseline.LeftOut, models.WhatIfLeftOut{SessionRollupID: id, Reason: models.WhatIfSessionGone})
		case found[i].CoveredCalls > 0 && (found[i].Currency == "" || found[i].Currency != s.currency):
			others = append(others, found[i].Usage...)
			s.baseline.LeftOut = append(s.baseline.LeftOut, models.WhatIfLeftOut{SessionRollupID: id, Calls: found[i].Calls, Reason: models.WhatIfCurrency})
		default:
			f := found[i]
			s.sessions = append(s.sessions, f)
			s.usage = append(s.usage, f.Usage...)
			s.baseline.Calls += f.Calls
			s.baseline.CoveredCalls += f.CoveredCalls
			addWhatIf(&s.baseline, f.LedgerAmounts)
		}
	}
	s.leftOut(others)
	return s, nil
}

func loadPeriod(db *gorm.DB, scope models.WhatIfScope) (*whatIfScope, error) {
	f := TotalsFilter{From: *scope.From, To: *scope.To, ProjectID: scope.ProjectID}
	if scope.AgentType != "" {
		f.AgentType = &scope.AgentType
	}
	var rows []models.LedgerDailyRollup
	const by = "category_id, tool, model, currency"
	if err := f.days(db).Select(by + ", " + daySums).Group(by).Scan(&rows).Error; err != nil {
		return nil, err
	}
	covered := map[string]int64{}
	for _, d := range rows {
		covered[d.Currency] += d.CoveredCalls
	}
	s := newWhatIfScope(covered)
	s.period = &f
	var leftOut int64
	var others []models.LedgerUsage
	for _, d := range rows {
		u := models.LedgerUsage{CategoryID: d.CategoryID, Tool: d.Tool, Model: d.Model, Currency: d.Currency, LedgerAmounts: d.LedgerAmounts}
		if d.Currency != s.currency {
			leftOut += d.Calls
			others = append(others, u)
			continue
		}
		s.baseline.Calls += d.Calls
		s.baseline.CoveredCalls += d.CoveredCalls
		if d.CategoryID != contextledger.CategoryNone {
			addWhatIf(&s.baseline, d.LedgerAmounts)
			s.usage = append(s.usage, u)
		}
	}
	s.leftOut(others)
	if leftOut > 0 {
		s.baseline.LeftOut = []models.WhatIfLeftOut{{Calls: leftOut, Reason: models.WhatIfCurrency}}
	}
	return s, nil
}

// leftOut keeps what matters of the usage in other currencies.
func (s *whatIfScope) leftOut(others []models.LedgerUsage) {
	s.elsewhere = calledIn(others)
	for _, u := range others {
		s.otherModels[u.Model] = true
	}
}

func addWhatIf(t *models.WhatIfTotals, a models.LedgerAmounts) {
	t.UncachedTokens += a.UncachedTokens
	t.CacheReadTokens += a.CacheReadTokens
	t.CacheWriteTokens += a.CacheWriteTokens
	t.OutputTokens += a.OutputTokens
	t.CostNanos += a.CostNanos
}

// readRaw calls what eachRaw was given. A session that has not all its raw rows
// is left out.
func (s *whatIfScope) readRaw(ctx context.Context, db *gorm.DB) error {
	if len(s.raw) == 0 {
		return nil
	}
	t := models.WhatIfTotals{LeftOut: slices.Clone(s.baseline.LeftOut)}
	for i := range s.sessions {
		one := &s.sessions[i]
		key := models.SessionKey{AppID: one.AppID, UserID: one.UserID, SessionID: one.SessionID}
		var gone *time.Time
		err := ErrBusy
		for errors.Is(err, ErrBusy) { // it waits for its turn, until ctx is done
			gone, err = readRaw(ctx, db, key, sizeLimit{maxCalls, maxBlocks}, func(l sessionLedger) {
				for _, r := range l.records {
					c := l.of[r]
					if c == nil || currencyOf(r) != s.currency {
						continue
					}
					price := l.price(r)
					if price.ID != 0 {
						s.prices[price.ID] = price
					}
					t.CoveredCalls++
					for _, u := range l.usage(c, r, price) {
						addWhatIf(&t, u.LedgerAmounts)
					}
				}
				for _, r := range s.raw {
					r.each(l)
				}
			})
		}
		if err != nil {
			return err
		}
		if gone != nil {
			t.LeftOut = append(t.LeftOut, models.WhatIfLeftOut{SessionRollupID: one.ID, Calls: one.Calls, Reason: models.WhatIfRawExpired})
			continue
		}
		var calls int64
		if err := requestOf(key).Records(db).Count(&calls).Error; err != nil {
			return err
		}
		t.Calls += calls
	}
	for _, r := range s.raw {
		r.done(t)
	}
	return nil
}

// saved is what a lever saves, by tool or server.
type saved map[string]*models.LedgerAmounts

func (s saved) add(name string, a models.LedgerAmounts) {
	if s[name] == nil {
		s[name] = &models.LedgerAmounts{}
	}
	addAmounts(s[name], a)
}

// from fills in out, for a baseline without these.
func (s saved) from(baseline models.WhatIfTotals, out *models.WhatIfLever) {
	projected := baseline
	out.ItemCount = len(s)
	for name, a := range s {
		projected.UncachedTokens -= a.UncachedTokens
		projected.CacheReadTokens -= a.CacheReadTokens
		projected.CacheWriteTokens -= a.CacheWriteTokens
		projected.CostNanos -= a.CostNanos
		out.Items = append(out.Items, models.WhatIfItem{Name: name, Blocks: a.Blocks,
			Tokens: a.UncachedTokens + a.CacheReadTokens + a.CacheWriteTokens, CostNanos: a.CostNanos})
	}
	slices.SortFunc(out.Items, func(a, b models.WhatIfItem) int {
		return cmp.Or(cmp.Compare(b.CostNanos, a.CostNanos), cmp.Compare(b.Tokens, a.Tokens), cmp.Compare(a.Name, b.Name))
	})
	out.Items = out.Items[:min(len(out.Items), maxWhatIfItems)]
	out.Baseline, out.Projected = &baseline, &projected
}

// truncate is LeverTruncate. A cut result is taken to be charged as before, in
// proportion to what is left of it.
type truncate struct {
	MaxTokens int `json:"max_tokens"`
}

func (truncate) ID() string                 { return LeverTruncate }
func (truncate) Level() contextledger.Level { return contextledger.LevelLedger }

func (t truncate) apply(_ context.Context, _ *gorm.DB, s *whatIfScope, out *models.WhatIfLever) error {
	cut := saved{}
	s.eachRaw(func(l sessionLedger) {
		for _, r := range l.records {
			c := l.of[r]
			if c == nil || currencyOf(r) != s.currency {
				continue
			}
			blocks, split, costs := l.divide(c, r, l.price(r))
			for i, b := range blocks {
				if b.Kind != contextledger.KindToolResult || b.Tokens <= t.MaxTokens {
					continue
				}
				gone := func(n int64) int64 {
					return n - int64(math.Round(float64(n)*float64(t.MaxTokens)/float64(b.Tokens)))
				}
				a := models.LedgerAmounts{UncachedTokens: gone(split[i].Uncached), CacheReadTokens: gone(split[i].Read),
					CacheWriteTokens: gone(split[i].Write), CostNanos: gone(costs[i])}
				if b.isFirst(c) {
					a.Blocks = 1
				}
				cut.add(b.tool, a)
			}
		}
	}, func(baseline models.WhatIfTotals) {
		if baseline.CoveredCalls == 0 {
			out.Skipped = models.WhatIfRawExpired
			return
		}
		cut.from(baseline, out)
	})
	return nil
}

// unusedMCP is LeverUnusedMCP.
type unusedMCP struct{}

func (unusedMCP) ID() string                 { return LeverUnusedMCP }
func (unusedMCP) Level() contextledger.Level { return contextledger.LevelRollup }

func (unusedMCP) apply(_ context.Context, _ *gorm.DB, s *whatIfScope, out *models.WhatIfLever) error {
	if s.elsewhere[models.LedgerOtherTools] {
		out.Skipped = models.WhatIfTooManyTools
		return nil
	}
	// There can still be servers that the vendor connects to (vendorRun).
	noMCP := !slices.ContainsFunc(s.usage, func(u models.LedgerUsage) bool { return u.CategoryID == contextledger.CategoryMCPToolDefs })
	byServer := func() {
		if noMCP {
			out.Skipped = models.WhatIfNoMCPTools
			return
		}
		servers, known := mcpServers(s.usage)
		if !known {
			out.Skipped = models.WhatIfTooManyTools
			return
		}
		s.unused(servers).from(s.baseline, out)
	}
	if s.sessions == nil || slices.ContainsFunc(s.sessions, func(r models.LedgerSessionRollup) bool { return r.RawExpiredOn != nil }) {
		byServer()
		return nil
	}
	tools := map[string]mcpTool{} // over all sessions
	s.eachRaw(func(l sessionLedger) {
		for _, t := range l.mcpTools(nil) {
			have := tools[t.Name]
			t.Called = t.Called || have.Called
			t.Defs = append(have.Defs, t.Defs...)
			tools[t.Name] = t
		}
	}, func(baseline models.WhatIfTotals) {
		if baseline.CoveredCalls == 0 || len(baseline.LeftOut) > len(s.baseline.LeftOut) { // rows went meanwhile
			byServer()
			return
		}
		out.Level = contextledger.LevelLedger
		if noMCP && len(tools) == 0 {
			out.Skipped = models.WhatIfNoMCPTools
			return
		}
		s.unused(slices.Collect(maps.Values(tools))).from(baseline, out)
	})
	return nil
}

func (s *whatIfScope) unused(tools []mcpTool) saved {
	out := saved{}
	for _, t := range tools {
		if t.Called || s.elsewhere[t.Server] {
			continue
		}
		for _, u := range t.Defs {
			if u.Currency == s.currency {
				out.add(t.Name, u.LedgerAmounts)
			}
		}
	}
	return out
}

// compression is LeverCompression. It needs request bodies, which are not read
// yet.
type compression struct{}

func (compression) ID() string                 { return LeverCompression }
func (compression) Level() contextledger.Level { return contextledger.LevelPayload }

func (compression) apply(_ context.Context, _ *gorm.DB, _ *whatIfScope, out *models.WhatIfLever) error {
	out.Skipped = models.WhatIfNotAvailable
	return nil
}
