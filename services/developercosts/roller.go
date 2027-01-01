// Package developercosts reports what coding agents cost per person (Enterprise,
// TAS-116): what went through gateways, and what the vendors report and bill
// beside them (services/vendorusage). Nothing of it is counted in a budget, and
// amounts in two currencies are never added.
package developercosts

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/partition"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

const (
	// RetentionDays is how many days are kept, and so the longest report.
	RetentionDays = 400

	// rollInterval is how often new calls are counted. Each time reads the whole
	// day again, which takes a second or two for a million calls.
	rollInterval = 10 * time.Minute
	// settleCycles is how many cycles a chat record must have been visible before
	// the cursor passes it: one with a lower id can be committed after it.
	settleCycles = 2
	// restFactor: after a day of the past is counted, the roller rests for so many
	// times as long as that took, at most maxRest. So the first fill takes a fifth
	// of one connection's time.
	restFactor  = 4
	maxRest     = time.Minute
	insertBatch = 500
	stopWait    = 10 * time.Second
)

// roller keeps agent_spend_days, on the leading replica. A day with new chat
// records is counted again from all of them and replaced, so late calls and
// repeated runs give the same rows.
type roller struct {
	db     *gorm.DB
	leader partition.Leader
	now    func() time.Time
	rest   func(context.Context, time.Duration) error

	// recent is the highest chat record at each recent cycle, oldest first.
	recent   []uint
	pruned   time.Time
	repriced atomic.Bool // stored costs changed
}

func newRoller(db *gorm.DB, leader partition.Leader) *roller {
	return &roller{db: dbhold.Unheld(db), leader: leader, now: time.Now, rest: rest}
}

// StartRoller counts the cost of the agents' calls per user and day on the leading
// replica until stop. In Community Edition it does nothing. stop has to be called
// before the lease is released.
func StartRoller(db *gorm.DB, leader partition.Leader) (stop func()) {
	if !config.IsEnterprise() {
		return func() {}
	}
	r := newRoller(db, leader)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	led := make(chan struct{}, 1)
	stopLeading := leader.OnLeading(func() {
		select {
		case led <- struct{}{}:
		default:
		}
	})
	stopSignal := replicas.OnSignal(replicas.SignalSpendRecalculated, func() { r.repriced.Store(true) })
	go func() {
		defer close(done)
		safe.Loop("developer costs", ctx.Done(), func() {
			ticker := time.NewTicker(rollInterval)
			defer ticker.Stop()
			for {
				if err := r.cycle(ctx, rollInterval); err != nil && ctx.Err() == nil {
					logger.Errorf("Developer costs: counting failed, next attempt in at most %s: %v", rollInterval, err)
				}
				select {
				case <-ctx.Done():
					return
				case <-led:
				case <-ticker.C:
				}
			}
		})
	}()
	return func() {
		stopLeading()
		stopSignal()
		cancel()
		select {
		case <-done:
		case <-time.After(stopWait):
			logger.Warnf("Developer costs: stopping timed out")
		}
	}
}

func rest(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

var errNotLeading = errors.New("this replica no longer leads")

// cycle counts the days with new calls, and then goes on with those of the past
// for about as long as budget (0: to the end).
func (r *roller) cycle(ctx context.Context, budget time.Duration) error {
	if !r.leader.IsLeader() {
		r.recent = nil // the next one starts from the stored cursor
		return nil
	}
	started := time.Now()
	db := r.db.WithContext(ctx)
	st, err := r.state(db)
	if err != nil {
		return err
	}
	if r.repriced.Swap(false) {
		if err := r.save(db, st, map[string]any{"counted_from": r.tomorrow()}); err != nil {
			r.repriced.Store(true)
			return err
		}
	}
	if err := r.countNew(ctx, db, st); err != nil {
		return err
	}
	if today := models.UTCDay(r.now()); !today.Equal(r.pruned) {
		if err := db.Where("day < ?", r.oldest()).Delete(&models.AgentSpendDay{}).Error; err != nil {
			return err
		}
		r.pruned = today
	}
	for models.UTCDay(*st.CountedFrom).After(r.oldest()) {
		if budget > 0 && time.Since(started) >= budget {
			return nil
		}
		day, before := models.UTCDay(*st.CountedFrom).AddDate(0, 0, -1), time.Now()
		if err := r.count(ctx, day); err != nil {
			return err
		}
		if err := r.save(db, st, map[string]any{"counted_from": day}); err != nil {
			return err
		}
		if err := r.rest(ctx, min(restFactor*time.Since(before), maxRest)); err != nil {
			return err
		}
	}
	if st.FilledAt == nil {
		return r.save(db, st, map[string]any{"filled_at": r.now().UTC()})
	}
	return nil
}

func (r *roller) tomorrow() time.Time { return models.UTCDay(r.now()).AddDate(0, 0, 1) }

// oldest is the first day that is kept.
func (r *roller) oldest() time.Time { return oldest(r.now()) }

func oldest(now time.Time) time.Time { return models.UTCDay(now).AddDate(0, 0, 1-RetentionDays) }

// state returns the state, whose CountedFrom is set.
func (r *roller) state(db *gorm.DB) (*models.AgentSpendState, error) {
	st := &models.AgentSpendState{ID: models.AgentSpendStateID}
	res := db.Limit(1).Find(st, models.AgentSpendStateID)
	if res.Error != nil || res.RowsAffected > 0 && st.CountedFrom != nil {
		return st, res.Error
	}
	last, err := lastRecord(db)
	if err != nil {
		return nil, err
	}
	from := r.tomorrow()
	st = &models.AgentSpendState{ID: models.AgentSpendStateID, CursorID: last, CountedFrom: &from}
	return st, db.Clauses(clause.OnConflict{UpdateAll: true}).Create(st).Error
}

func (r *roller) save(db *gorm.DB, st *models.AgentSpendState, columns map[string]any) error {
	if err := db.Model(st).Updates(columns).Error; err != nil {
		return err
	}
	return db.First(st, models.AgentSpendStateID).Error
}

func lastRecord(db *gorm.DB) (id uint, err error) {
	return id, db.Model(&models.LLMChatRecord{}).Select("COALESCE(MAX(id), 0)").Scan(&id).Error
}

// countNew counts the days of the chat records above the cursor, and moves the
// cursor past those that have settled.
func (r *roller) countNew(ctx context.Context, db *gorm.DB, st *models.AgentSpendState) error {
	at := r.now().UTC()
	last, err := lastRecord(db)
	if err != nil {
		return err
	}
	if last > st.CursorID {
		day := models.UTCDaySQL(db)
		text := day // SQLite's is text
		if db.Dialector.Name() == "postgres" {
			text = "TO_CHAR(" + day + ", 'YYYY-MM-DD')"
		}
		var days []string
		if err := db.Model(&models.LLMChatRecord{}).Distinct(text).Where("id > ? AND id <= ?", st.CursorID, last).
			Where(agentCallSQL).Where(day+" IS NOT NULL"). // a time can be missing, or not readable on SQLite
			Pluck(text, &days).Error; err != nil {
			return fmt.Errorf("finding the days with new calls: %w", err)
		}
		for _, d := range days {
			day, err := time.Parse(time.DateOnly, d)
			if err != nil {
				return err
			}
			if day.Before(r.oldest()) {
				continue
			}
			if err := r.count(ctx, day); err != nil {
				return err
			}
		}
	}
	columns := map[string]any{"counted_at": at}
	if r.recent = append(r.recent, last); len(r.recent) > settleCycles {
		columns["cursor_id"] = max(r.recent[0], st.CursorID)
		r.recent = r.recent[1:]
	}
	return r.save(db, st, columns)
}

// agentCallSQL is which calls count: those of coding agents.
var agentCallSQL = "llm_chat_records.agent_type_id <> '' AND " + models.NotOwnCallSQL("llm_chat_records.")

// count replaces what is stored of a day.
func (r *roller) count(ctx context.Context, day time.Time) error {
	db := r.db.WithContext(ctx)
	usage, err := models.ReadUsage(db, day, day.AddDate(0, 0, 1))
	if err != nil {
		return err
	}
	var rows []models.AgentSpendDay
	if err := usage.Query.Where(agentCallSQL).
		Select("COALESCE(NULLIF(llm_chat_records.identity_user_id, 0), llm_chat_records.user_id, 0) AS user_id, " +
			"COALESCE(llm_chat_records.currency, '') AS currency, " + usage.Requests() + " AS requests, COALESCE(SUM(llm_chat_records.cost), 0) AS cost").
		Group("1, 2").Order("1, 2").Find(&rows).Error; err != nil {
		return fmt.Errorf("counting %s: %w", day.Format(time.DateOnly), err)
	}
	type key struct {
		user     uint
		currency string
	}
	at := map[key]int{}
	sums := rows[:0]
	for _, row := range rows {
		row.Day, row.Currency = day, models.ShortCurrency(row.Currency)
		k := key{row.UserID, row.Currency}
		if i, ok := at[k]; ok { // "" and USD
			sums[i].Requests += row.Requests
			sums[i].Cost += row.Cost
			continue
		}
		at[k] = len(sums)
		sums = append(sums, row)
	}
	if !r.leader.IsLeader() {
		return errNotLeading
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("day = ?", day).Delete(&models.AgentSpendDay{}).Error; err != nil || len(sums) == 0 {
			return err
		}
		return tx.CreateInBatches(sums, insertBatch).Error
	})
}
