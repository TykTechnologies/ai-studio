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
		if s.otherModels[m.From] {
			out.Skipped = models.WhatIfCurrency
		}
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
		known := moved.CacheWrite1hTokens != nil
		var err error
		if known {
			hour = *moved.CacheWrite1hTokens
		} else if hour, known, err = s.hourWrites(db, m.From, moved.CacheWriteTokens); err != nil {
			return err
		}
		if !known {
			out.Skipped = models.WhatIfCacheSplit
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

// cacheWrites are tokens written to the cache, and those of them that are kept for
// an hour.
type cacheWrites struct{ all, hour int64 }

// hourWrites are how many of the written tokens, which the covered calls of a model
// wrote to the cache, are kept for an hour. It is for rollups that do not have them
// apart (models.LedgerAmounts); the chat records do. Those can have calls that are
// not covered or not in a rollup yet, so known is false when the calls differ and
// the records have more tokens.
func (s *whatIfScope) hourWrites(db *gorm.DB, model string, written int64) (hour int64, known bool, err error) {
	w, read := s.recorded[model]
	if !read {
		if w, err = s.recordedWrites(db, model); err != nil {
			return 0, false, err
		}
		s.recorded[model] = w
	}
	switch {
	case w.all < written: // records are gone
		return 0, false, nil
	case w.hour == 0:
		return 0, true, nil
	case w.hour == w.all:
		return written, true, nil
	}
	return w.hour, w.all == written, nil
}

// recordedWrites are the cache writes in the chat records of a model's calls that
// can be covered: those with a session.
func (s *whatIfScope) recordedWrites(db *gorm.DB, model string) (w cacheWrites, err error) {
	q := db.Model(&models.LLMChatRecord{}).Where(models.NotOwnCallSQL("")).Where("app_id <> 0 AND session_id <> '' AND name = ?", model)
	columns := "currency, agent_type_id, agent_type_source"
	sessions := map[models.SessionKey]bool{}
	if f := s.period; f != nil {
		if isSQLite(db) {
			// It has the time as text in its writer's zone. The wider range is for the
			// index.
			const zones = 15 * time.Hour
			q = q.Where("time_stamp >= ? AND time_stamp < ? AND strftime('%Y-%m-%d', time_stamp) >= ? AND strftime('%Y-%m-%d', time_stamp) < ?",
				f.From.Add(-zones), f.To.Add(zones), f.From.Format(time.DateOnly), f.To.Format(time.DateOnly))
		} else {
			q = q.Where("time_stamp >= ? AND time_stamp < ?", f.From, f.To)
		}
		if f.ProjectID != nil && *f.ProjectID == 0 {
			q = q.Where("(project_id IS NULL OR project_id = 0)")
		} else if f.ProjectID != nil {
			q = q.Where("project_id = ?", *f.ProjectID)
		}
	} else {
		columns = "currency, app_id, identity_user_id, session_id"
		var apps []uint
		var ids []string
		for _, one := range s.sessions {
			apps, ids = append(apps, one.AppID), append(ids, one.SessionID)
			sessions[models.SessionKey{AppID: one.AppID, UserID: one.UserID, SessionID: one.SessionID}] = true
		}
		q = q.Where("app_id IN ? AND session_id IN ?", apps, ids)
	}
	var groups []struct {
		models.LLMChatRecord
		Written, Hour int64
	}
	if err := q.Select(columns + ", COALESCE(SUM(cache_write_prompt_tokens), 0) AS written, COALESCE(SUM(cache_write_1h_prompt_tokens), 0) AS hour").
		Group(columns).Scan(&groups).Error; err != nil {
		return w, err
	}
	for i := range groups {
		g := &groups[i]
		r := &g.LLMChatRecord
		switch {
		case currencyOf(r) != s.currency,
			s.period == nil && !sessions[models.SessionKey{AppID: r.AppID, UserID: userOf(r), SessionID: r.SessionID}],
			s.period != nil && s.period.AgentType != nil && agentTypeOf(r) != *s.period.AgentType:
			continue
		}
		w.all, w.hour = w.all+g.Written, w.hour+g.Hour
	}
	return w, nil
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
