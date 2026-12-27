package ledger

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const insertBatch = 500

// ofSession selects a session's rows in a rollup table.
func ofSession(db *gorm.DB, r *models.LedgerRollRequest) *gorm.DB {
	return db.Where("app_id = ? AND user_id = ? AND session_id = ?", r.AppID, r.UserID, r.SessionID)
}

const (
	// A session is computed from its first maxCalls calls, and no more of them
	// than have maxBlocks blocks together. That takes about 100 MB at most.
	maxCalls  = 10_000
	maxBlocks = 100_000
)

// sizeLimit is maxCalls and maxBlocks, except in tests.
type sizeLimit struct{ calls, blocks int }

// period is a time range, without its end.
type period struct{ from, to time.Time }

// allTime has every call.
var allTime = period{to: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)}

// loadRecords reads the chat records of a session, up to the limit, in order of
// time and id: the same records give the same result. over is whether there are
// more.
func loadRecords(db *gorm.DB, r *models.LedgerRollRequest, limit sizeLimit) (records []models.LLMChatRecord, over bool, err error) {
	err = r.Records(db).Select("id", "name", "vendor", "requested_model", "llm_id", "app_id", "time_stamp", "cost", "currency", "interaction_type",
		"prompt_tokens", "response_tokens", "cache_read_prompt_tokens", "cache_write_prompt_tokens",
		"team_id", "project_id", "identity_user_id", "session_id", "agent_type_id", "agent_type_source", "turn_id", "request_class", "request_id").
		Order("time_stamp, id").Limit(limit.calls + 1).Find(&records).Error
	if err != nil {
		return nil, false, fmt.Errorf("reading its chat records: %w", err)
	}
	if len(records) > limit.calls {
		return records[:limit.calls], true, nil
	}
	return records, false, nil
}

// loadSession reads the rows of a session, up to the limit: its chat records, and
// the raw ledger of the calls in a period. over is whether there are more.
func loadSession(db *gorm.DB, r *models.LedgerRollRequest, raw period, limit sizeLimit) (rows sessionRows, over bool, err error) {
	if rows.records, over, err = loadRecords(db, r, limit); err != nil {
		return rows, false, err
	}
	if err = ofSession(db, r).Where("called_at >= ? AND called_at < ?", raw.from, raw.to).
		Order("called_at, call_id").Limit(limit.calls).Find(&rows.calls).Error; err != nil || len(rows.calls) == 0 {
		return rows, over, err
	}
	// called_at leaves out the partitions of other days.
	last := rows.calls[len(rows.calls)-1].CalledAt
	err = db.Raw(`SELECT b.* FROM ledger_calls c JOIN ledger_blocks b ON b.call_id = c.call_id AND b.called_at = c.called_at
		WHERE c.app_id = ? AND c.user_id = ? AND c.session_id = ? AND c.called_at >= ? AND c.called_at <= ?
		ORDER BY b.called_at, b.call_id, b.part, b.ordinal LIMIT ?`,
		r.AppID, r.UserID, r.SessionID, raw.from, last, limit.blocks+1).Scan(&rows.blocks).Error
	if err != nil || len(rows.blocks) <= limit.blocks {
		return rows, over, err
	}
	// The first call that has not all its blocks, and those after it, count as
	// calls without a row.
	cut := rows.blocks[limit.blocks]
	after := func(at time.Time, id []byte) bool {
		return cmp.Or(at.Compare(cut.CalledAt), slices.Compare(id, cut.CallID)) >= 0
	}
	rows.calls = slices.DeleteFunc(rows.calls, func(c models.LedgerCall) bool { return after(c.CalledAt, c.CallID) })
	rows.blocks = slices.DeleteFunc(rows.blocks, func(b models.LedgerBlock) bool { return after(b.CalledAt, b.CallID) })
	return rows, true, nil
}

// addLater counts the calls of a session after those it was computed from. They
// belong to its last turn.
func addLater(db *gorm.DB, r *models.LedgerRollRequest, records []models.LLMChatRecord, got *rollups) error {
	all, err := countDays(db, r, time.Time{})
	if err != nil {
		return err
	}
	later := map[dayKey]*models.LedgerDailyRollup{}
	for _, d := range all {
		mergeDay(later, d)
	}
	for i := range records {
		d := dayOf(&records[i])
		d.Calls = -1
		mergeDay(later, d)
	}
	days, n := map[dayKey]*models.LedgerDailyRollup{}, int64(0)
	for _, d := range got.days {
		mergeDay(days, d)
	}
	for _, d := range later {
		if d.Calls > 0 {
			n += d.Calls
			mergeDay(days, *d)
		}
	}
	var last []models.LLMChatRecord
	if err := r.Records(db).Select("id", "time_stamp").Order("time_stamp DESC, id DESC").Limit(1).Find(&last).Error; err != nil {
		return err
	}
	turn := &got.turns[len(got.turns)-1]
	got.days = sortedDays(days)
	got.session.Calls += n
	turn.Calls += n
	if len(last) > 0 {
		end := moment(last[0].TimeStamp)
		got.session.EndedAt, turn.EndedAt = latest(got.session.EndedAt, end), latest(turn.EndedAt, end)
	}
	return nil
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// countDays counts the calls of a request from a day on.
func countDays(db *gorm.DB, r *models.LedgerRollRequest, from time.Time) ([]models.LedgerDailyRollup, error) {
	since, day := from, `to_char(time_stamp AT TIME ZONE 'UTC', 'YYYY-MM-DD')`
	if isSQLite(db) {
		// It has the time as text in its writer's zone.
		day = `strftime('%Y-%m-%d', time_stamp)`
		if !from.IsZero() {
			since = from.Add(-15 * time.Hour)
		}
	}
	var groups []struct {
		models.LLMChatRecord
		Day   string
		Calls int64
	}
	const columns = "project_id, team_id, agent_type_id, agent_type_source, llm_id, name, currency"
	err := r.Records(db).Select(day+" AS day, "+columns+", COUNT(*) AS calls").
		Where("time_stamp >= ?", since).Group(day + ", " + columns).Scan(&groups).Error
	if err != nil {
		return nil, err
	}
	days := map[dayKey]*models.LedgerDailyRollup{}
	for i := range groups {
		g := &groups[i]
		if g.TimeStamp, err = time.Parse(time.DateOnly, g.Day); err != nil {
			return nil, err
		}
		row := dayOf(&g.LLMChatRecord)
		if row.Day.Before(from) {
			continue
		}
		row.AppID, row.UserID, row.CategoryID, row.Calls = r.AppID, r.UserID, contextledger.CategoryNone, g.Calls
		mergeDay(days, row)
	}
	return sortedDays(days), nil
}

// daysWithoutSession counts, from a day on, the calls of an App and user that
// have an agent type and no session. They have no ledger rows.
func daysWithoutSession(db *gorm.DB, r *models.LedgerRollRequest, from time.Time) ([]models.LedgerDailyRollup, error) {
	days, err := countDays(db, r, from)
	return slices.DeleteFunc(days, func(d models.LedgerDailyRollup) bool { return d.AgentType == "" }), err
}

// lockUser keeps other writers of the rollups of an App and user out until tx
// ends. SQLite has one writer.
func lockUser(tx *gorm.DB, appID, userID uint) error {
	if isSQLite(tx) {
		return nil
	}
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", fmt.Sprintf("ledger rollups %d/%d", appID, userID)).Error
}

// storedSession is a session's rollup, nil for none.
func storedSession(db *gorm.DB, r *models.LedgerRollRequest) (*models.LedgerSessionRollup, error) {
	var s []models.LedgerSessionRollup
	if err := ofSession(db, r).Find(&s).Error; err != nil || len(s) == 0 {
		return nil, err
	}
	return &s[0], nil
}

// writeSession replaces the rollups of a session and its turns.
// stored is what there is of it.
func writeSession(tx *gorm.DB, r *models.LedgerRollRequest, stored *models.LedgerSessionRollup, got rollups, now time.Time) error {
	var unit []uint
	if err := tx.Model(&models.WorkUnit{}).Where("type = ? AND app_id = ? AND user_id = ? AND external_key = ?",
		models.WorkUnitSession, r.AppID, r.UserID, r.SessionID).Pluck("id", &unit).Error; err != nil {
		return err
	}
	if len(unit) > 0 {
		got.session.WorkUnitID = &unit[0]
	}
	if stored != nil { // insights and what-if results refer to it
		got.session.ID = stored.ID
	}
	got.session.UpdatedAt = now
	// Save sets UpdatedAt itself. writeInsights knows the rollup by it.
	if err := tx.Session(&gorm.Session{NowFunc: func() time.Time { return now }}).Save(got.session).Error; err != nil {
		return err
	}
	if err := ofSession(tx, r).Delete(&models.LedgerTurnRollup{}).Error; err != nil {
		return err
	}
	for i := range got.turns {
		got.turns[i].UpdatedAt = now
	}
	return tx.CreateInBatches(got.turns, insertBatch).Error
}

// writeShares replaces a session's shares of its days from a day on, and adds
// the days they are of to changed.
func writeShares(tx *gorm.DB, r *models.LedgerRollRequest, days []models.LedgerDailyRollup, from time.Time, changed map[time.Time]bool) error {
	var before []time.Time
	mine := func() *gorm.DB { return ofSession(tx.Model(&models.LedgerSessionDay{}), r).Where("day >= ?", from) }
	if err := mine().Distinct().Pluck("day", &before).Error; err != nil {
		return err
	}
	for _, day := range before {
		changed[day.UTC()] = true
	}
	if err := mine().Delete(&models.LedgerSessionDay{}).Error; err != nil {
		return err
	}
	var rows []models.LedgerSessionDay
	for _, d := range days {
		if d.Day.Before(from) {
			continue
		}
		changed[d.Day] = true
		rows = append(rows, models.LedgerSessionDay{
			AppID: d.AppID, UserID: d.UserID, Day: d.Day, SessionID: r.SessionID, ProjectID: d.ProjectID, TeamID: d.TeamID,
			AgentType: d.AgentType, LLMID: d.LLMID, Model: d.Model, CategoryID: d.CategoryID, Tool: d.Tool, Currency: d.Currency,
			Calls: d.Calls, CoveredCalls: d.CoveredCalls, LedgerAmounts: d.LedgerAmounts,
		})
	}
	return tx.CreateInBatches(rows, insertBatch).Error
}

const (
	dayKeyColumns = "day, user_id, app_id, project_id, team_id, agent_type, llm_id, model, category_id, tool, currency"
	daySums       = `SUM(calls) AS calls, SUM(covered_calls) AS covered_calls, SUM(blocks) AS blocks, SUM(bytes) AS bytes,
		SUM(uncached_tokens) AS uncached_tokens, SUM(cache_read_tokens) AS cache_read_tokens, SUM(cache_write_tokens) AS cache_write_tokens,
		SUM(output_tokens) AS output_tokens, SUM(carried_tokens) AS carried_tokens, SUM(apportioned_tokens) AS apportioned_tokens,
		SUM(cost_nanos) AS cost_nanos, SUM(carried_cost_nanos) AS carried_cost_nanos,
		CASE WHEN SUM(CASE WHEN cache_write_tokens <> 0 AND cache_write_1h_tokens IS NULL THEN 1 ELSE 0 END) = 0
			THEN SUM(cache_write_1h_tokens) END AS cache_write_1h_tokens` // as addHourWrites
)

// writeDay replaces a day of an App and user by the sum of its shares.
func writeDay(tx *gorm.DB, appID, userID uint, day, now time.Time) error {
	var rows []models.LedgerDailyRollup
	of := tx.Where("app_id = ? AND user_id = ? AND day = ?", appID, userID, day).Session(&gorm.Session{})
	if err := of.Model(&models.LedgerSessionDay{}).Select(dayKeyColumns + ", " + daySums).Group(dayKeyColumns).Scan(&rows).Error; err != nil {
		return err
	}
	// Read after the shares, and pruning moves it before it deletes any: when
	// the day is not before it, the sum had all of them.
	if from, err := sessionDaysFrom(tx); err != nil || day.Before(from) {
		return err
	}
	if err := of.Delete(&models.LedgerDailyRollup{}).Error; err != nil {
		return err
	}
	for i := range rows {
		rows[i].Day, rows[i].UpdatedAt = day, now
	}
	return tx.CreateInBatches(limitTools(rows), insertBatch).Error
}

// sessionDaysFrom is LedgerSettings.SessionDaysFrom, the zero time for none.
func sessionDaysFrom(db *gorm.DB) (time.Time, error) {
	var s []models.LedgerSettings
	if err := db.Select("session_days_from").Where("id = ?", 1).Find(&s).Error; err != nil || len(s) == 0 || s[0].SessionDaysFrom == nil {
		return time.Time{}, err
	}
	return s[0].SessionDaysFrom.UTC(), nil
}

// loadPrices returns the list prices of today.
func loadPrices(ctx context.Context, db *gorm.DB) (listPrice, error) {
	p, err := loadPriceList(ctx, db)
	return p.of, err
}

type priceList struct {
	of   listPrice
	rows []models.ModelPrice
}

// cheaper reports whether the vendor has a model that costs at most a third, for
// input and for output. Only one with both prices generates text.
func (l *priceList) cheaper(than models.ModelPrice) bool {
	return slices.ContainsFunc(l.rows, func(p models.ModelPrice) bool {
		return p.Vendor == than.Vendor && cmp.Or(p.Currency, "USD") == cmp.Or(than.Currency, "USD") &&
			p.CPIT > 0 && p.CPT > 0 && 3*p.CPIT <= than.CPIT && 3*p.CPT <= than.CPT
	})
}

func loadPriceList(ctx context.Context, db *gorm.DB) (priceList, error) {
	var rows []models.ModelPrice
	if err := db.WithContext(ctx).Find(&rows).Error; err != nil {
		return priceList{}, err
	}
	type key struct{ vendor, model string }
	prices := make(map[key]models.ModelPrice, len(rows))
	for _, p := range rows {
		if p.CPT != 0 || p.CPIT != 0 || p.CacheReadPT != 0 || p.CacheWritePT != 0 || p.CacheWrite1hPT != 0 {
			prices[key{p.Vendor, p.ModelName}] = p
		}
	}
	// As the gateway prices a call: by the name the vendor reported, else by the
	// one the caller asked for.
	return priceList{rows: rows, of: func(r *models.LLMChatRecord) models.ModelPrice {
		if p, ok := prices[key{r.Vendor, r.Name}]; ok {
			return p
		}
		return prices[key{r.Vendor, r.RequestedModel}]
	}}, nil
}

// requestAll requests the rollups of every session whose days can still change.
// The caller has changed what their calls cost.
func requestAll(ctx context.Context, db *gorm.DB, now time.Time) error {
	from, err := sessionDaysFrom(db.WithContext(ctx))
	if err != nil {
		return err
	}
	order := "app_id, user_id, session_id"
	if !isSQLite(db) {
		order += ` COLLATE "C"`
	}
	// In the order of RequestLedgerRolls, here and below. A session that is being
	// computed for the first time is not in the rollups yet.
	err = db.WithContext(ctx).Exec(`INSERT INTO ledger_roll_requests (app_id, user_id, session_id, changes, queued_at, due_at, since_day)
		SELECT app_id, user_id, session_id, changes, queued_at, due_at, since_day FROM ledger_roll_requests WHERE session_id <> '' ORDER BY ` + order + `
		ON CONFLICT (app_id, user_id, session_id) DO UPDATE SET changes = ledger_roll_requests.changes + 1`).Error
	if err != nil {
		return err
	}
	for after := uint(0); ; {
		var ids []uint
		err := db.WithContext(ctx).Model(&models.LedgerSessionRollup{}).
			Where("id > ? AND raw_expired_on IS NULL AND ended_at >= ?", after, from).Order("id").Limit(1000).Pluck("id", &ids).Error
		if err != nil || len(ids) == 0 {
			return err
		}
		// One that waits already may have been read with the old costs.
		err = db.WithContext(ctx).Exec(`INSERT INTO ledger_roll_requests (app_id, user_id, session_id, changes, queued_at, due_at, since_day)
			SELECT app_id, user_id, session_id, 1, ?, ?, ? FROM ledger_session_rollups WHERE id IN ? ORDER BY `+order+`
			ON CONFLICT (app_id, user_id, session_id) DO UPDATE SET changes = ledger_roll_requests.changes + 1`,
			now, now, now.Truncate(24*time.Hour), ids).Error
		if err != nil {
			return err
		}
		after = slices.Max(ids)
	}
}
