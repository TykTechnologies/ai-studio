package ledger

import (
	"cmp"
	"context"
	"math"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// routing is LeverRouting.
type routing struct {
	From     string `json:"from"`
	ToVendor string `json:"to_vendor"`
	ToModel  string `json:"to_model"`
}

func (routing) ID() string                 { return LeverRouting }
func (routing) Level() contextledger.Level { return contextledger.LevelRollup }

func (m routing) apply(_ context.Context, db *gorm.DB, s *whatIfScope, out *models.WhatIfLever) error {
	var moved models.LedgerAmounts
	for _, u := range s.usage {
		if u.Model == m.From && u.Currency == s.currency {
			addAmounts(&moved, u.LedgerAmounts)
		}
	}
	if moved.UncachedTokens+moved.CacheReadTokens+moved.CacheWriteTokens+moved.OutputTokens == 0 {
		out.Skipped = models.WhatIfModelNotUsed
		return nil
	}
	var prices []models.ModelPrice
	if err := db.Where("vendor = ? AND model_name = ?", m.ToVendor, m.ToModel).Limit(1).Find(&prices).Error; err != nil {
		return err
	}
	if len(prices) == 0 || (prices[0].CPIT == 0 && prices[0].CPT == 0) {
		out.Skipped = models.WhatIfNoPrice
		return nil
	}
	p := prices[0]
	if cmp.Or(p.Currency, "USD") != s.currency {
		out.Skipped = models.WhatIfCurrency
		return nil
	}
	stored := p
	// Without a price for the cache, its tokens are not free.
	p.CacheReadPT, p.CacheWritePT = cmp.Or(p.CacheReadPT, p.CPIT), cmp.Or(p.CacheWritePT, p.CPIT)
	var hour int64
	if moved.CacheWriteTokens > 0 && models.CacheWrite1hPriceFor(p.CacheWritePT, p.CacheWrite1hPT) != p.CacheWritePT {
		var known bool
		var err error
		if hour, known, err = s.hourWrites(db, m.From, moved.CacheWriteTokens); err != nil {
			return err
		}
		if !known {
			out.Skipped = models.WhatIfMixedLifetime
			return nil
		}
	}
	cost := listCost(p, moved.UncachedTokens, moved.OutputTokens, moved.CacheReadTokens, moved.CacheWriteTokens, hour)
	if cost == 0 { // a price below 0 or far too high: the model is not free
		out.Skipped = models.WhatIfNoPrice
		return nil
	}
	s.prices[p.ID] = stored
	baseline, projected := s.baseline, s.baseline
	projected.CostNanos += cost - moved.CostNanos
	out.Baseline, out.Projected, out.QualityUnknown = &baseline, &projected, true
	return nil
}

// hourWrites are how many of the written tokens, which the covered calls of a model
// wrote to the cache, are kept for an hour. The rollups do not have them apart, the
// chat records do. Those can have calls that are not covered or not in a rollup yet,
// so known is false when the calls differ and the records have more tokens.
func (s *whatIfScope) hourWrites(db *gorm.DB, model string, written int64) (hour int64, known bool, err error) {
	var scopes []*gorm.DB
	if s.period != nil {
		q := db.Model(&models.LLMChatRecord{}).Where("time_stamp >= ? AND time_stamp < ?", s.period.From, s.period.To).Where(models.NotOwnCallSQL(""))
		if s.period.ProjectID != nil {
			q = q.Where("COALESCE(project_id, 0) = ?", *s.period.ProjectID) // 0 is no project
		}
		scopes = append(scopes, q)
	}
	for _, one := range s.sessions {
		scopes = append(scopes, requestOf(models.SessionKey{AppID: one.AppID, UserID: one.UserID, SessionID: one.SessionID}).Records(db))
	}
	var all struct{ Written, Hour int64 }
	for _, q := range scopes {
		var got []struct {
			AgentTypeID, AgentTypeSource string
			Written, Hour                int64
		}
		if err := q.Where("name = ? AND COALESCE(NULLIF(currency, ''), 'USD') = ?", model, s.currency).
			Select("COALESCE(agent_type_id, '') AS agent_type_id, COALESCE(agent_type_source, '') AS agent_type_source, " +
				"COALESCE(SUM(cache_write_prompt_tokens), 0) AS written, COALESCE(SUM(cache_write_1h_prompt_tokens), 0) AS hour").
			Group("1, 2").Scan(&got).Error; err != nil {
			return 0, false, err
		}
		for _, g := range got {
			// A record can have the agent type as it was declared.
			var r models.LLMChatRecord
			r.AgentTypeID, r.AgentTypeSource = g.AgentTypeID, g.AgentTypeSource
			if s.period == nil || s.period.AgentType == nil || agentTypeOf(&r) == *s.period.AgentType {
				all.Written, all.Hour = all.Written+g.Written, all.Hour+g.Hour
			}
		}
	}
	switch {
	case all.Written < written: // records are gone
		return 0, false, nil
	case all.Hour == 0:
		return 0, true, nil
	case all.Hour == all.Written:
		return written, true, nil
	}
	return all.Hour, all.Written == written, nil
}

// listCost is what tokens cost at a list price. hour is the part of write that
// is kept for an hour.
func listCost(p models.ModelPrice, uncached, output, read, write, hour int64) int64 {
	return nanos(models.ChatRecordCostTTL(p.Vendor, p.CPT, p.CPIT, p.CacheWritePT, p.CacheWrite1hPT, p.CacheReadPT,
		int(uncached), int(output), int(write), int(hour), int(read)))
}

// cacheLifetime is LeverCacheLifetime. With an hour, a thread that pauses for more
// than 5 minutes reads what it shares with the call before, and does not write it
// again. With 5 minutes it is the other way round, where it had written for an
// hour. What other threads keep in the cache is not taken into account.
type cacheLifetime struct {
	Minutes int `json:"minutes"`
}

func (cacheLifetime) ID() string                 { return LeverCacheLifetime }
func (cacheLifetime) Level() contextledger.Level { return contextledger.LevelLedger }

// lifetimeVendors let the client choose how long a cache write is kept.
var lifetimeVendors = []string{string(models.ANTHROPIC), string(models.BEDROCK)}

func (t cacheLifetime) apply(_ context.Context, _ *gorm.DB, s *whatIfScope, out *models.WhatIfLever) error {
	var change models.WhatIfTotals
	var applies, unpriced bool
	s.eachRaw(func(l sessionLedger) {
		type cache struct {
			thread, model string
			llm           uint
		}
		type before struct {
			at    time.Time
			hour  bool // it or one before it wrote for an hour
			short bool // the last write had a part for 5 minutes
		}
		last := map[cache]before{}
		for _, r := range l.records {
			c := l.of[r]
			if c == nil || currencyOf(r) != s.currency || !slices.Contains(lifetimeVendors, r.Vendor) || c.CacheReadTokens+c.CacheWriteTokens == 0 {
				continue
			}
			k := cache{c.ThreadID, c.Model, c.LLMID}
			b := last[k]
			now := before{c.CalledAt, b.hour || c.CacheWrite1hTokens > 0, b.short}
			if c.CacheWriteTokens > 0 {
				now.short = c.CacheWrite1hTokens < c.CacheWriteTokens
			}
			last[k] = now
			applies = true
			p := l.price(r)
			was := listCost(p, c.UncachedTokens, c.OutputTokens, c.CacheReadTokens, c.CacheWriteTokens, c.CacheWrite1hTokens)
			if was == 0 || p.CacheReadPT == 0 || p.CacheWritePT == 0 || (p.CacheWrite1hPT == 0 && (t.Minutes == 60 || c.CacheWrite1hTokens > 0)) {
				unpriced = true
				continue
			}
			read, write := c.CacheReadTokens, c.CacheWriteTokens
			if pause := c.CalledAt.Sub(b.at); !b.at.IsZero() && pause > 5*time.Minute && pause <= time.Hour {
				if more := min(l.kept(c)-read, write); t.Minutes == 60 && b.short && more > 0 {
					read, write = read+more, write-more
				} else if t.Minutes == 5 && b.hour {
					read, write = 0, read+write
				}
			}
			hour := int64(0)
			if t.Minutes == 60 {
				hour = write
			}
			// What the call cost, at the rate of its list prices: it can have been
			// charged with a discount.
			cost := nanos(r.Cost)
			changed := int64(math.Round(float64(cost) * float64(listCost(p, c.UncachedTokens, c.OutputTokens, read, write, hour)) / float64(was)))
			change.CacheReadTokens += read - c.CacheReadTokens
			change.CacheWriteTokens += write - c.CacheWriteTokens
			change.CostNanos += changed - cost
		}
	}, func(baseline models.WhatIfTotals) {
		switch {
		case baseline.CoveredCalls == 0:
			out.Skipped = models.WhatIfRawExpired
		case !applies:
			out.Skipped = models.WhatIfNoLifetime
		case unpriced:
			out.Skipped = models.WhatIfNoPrice
		default:
			projected := baseline
			projected.CacheReadTokens += change.CacheReadTokens
			projected.CacheWriteTokens += change.CacheWriteTokens
			projected.CostNanos += change.CostNanos
			out.Baseline, out.Projected = &baseline, &projected
		}
	})
	return nil
}

// kept are the tokens a call shares with its parent.
func (l *ledger) kept(c *call) (n int64) {
	if c.parent == nil {
		return 0
	}
	for _, b := range l.blocksOf(c) {
		if string(b.CallID) != string(c.CallID) {
			n += int64(b.Tokens)
		}
	}
	return n
}

// budget is LeverBudget. The rollups have days, so a day on which the budget was
// reached counts in proportion to its cost.
type budget struct {
	Amount float64 `json:"amount"` // in the run's currency
	Per    string  `json:"per"`    // day or month, in UTC
}

func (budget) ID() string                 { return LeverBudget }
func (budget) Level() contextledger.Level { return contextledger.LevelRollup }

func (b budget) apply(_ context.Context, db *gorm.DB, s *whatIfScope, out *models.WhatIfLever) error {
	if s.sessions != nil {
		out.Skipped = models.WhatIfNeedsPeriod
		return nil
	}
	var days []models.LedgerDailyRollup
	if err := s.period.days(db).Where("currency = ?", s.currency).Select("day, " + daySums).Group("day").Order("day").Scan(&days).Error; err != nil {
		return err
	}
	amount := int64(math.Round(b.Amount * 1e9))
	baseline := s.baseline
	projected := models.WhatIfTotals{LeftOut: baseline.LeftOut}
	var window string
	var spent int64
	for _, d := range days {
		format := time.DateOnly
		if b.Per == "month" {
			format = "2006-01"
		}
		if w := d.Day.UTC().Format(format); w != window {
			window, spent = w, 0
		}
		allowed := min(d.CostNanos, max(amount-spent, 0))
		over := d.CostNanos - allowed
		if over > 0 && spent <= amount {
			out.Items = append(out.Items, models.WhatIfItem{Name: d.Day.UTC().Format(time.DateOnly)})
		}
		if over > 0 {
			out.Items[len(out.Items)-1].CostNanos += over
		}
		spent += d.CostNanos
		share := 1.0
		switch {
		case d.CostNanos > 0:
			share = float64(allowed) / float64(d.CostNanos)
		case spent > amount:
			share = 0
		}
		part := func(n int64) int64 { return int64(math.Round(float64(n) * share)) }
		projected.Calls += part(d.Calls)
		projected.CoveredCalls += part(d.CoveredCalls)
		projected.UncachedTokens += part(d.UncachedTokens)
		projected.CacheReadTokens += part(d.CacheReadTokens)
		projected.CacheWriteTokens += part(d.CacheWriteTokens)
		projected.OutputTokens += part(d.OutputTokens)
		projected.CostNanos += allowed
	}
	out.ItemCount = len(out.Items)
	out.Items = out.Items[:min(len(out.Items), maxWhatIfItems)]
	out.Baseline, out.Projected = &baseline, &projected
	return nil
}
