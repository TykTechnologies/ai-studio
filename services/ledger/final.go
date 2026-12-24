package ledger

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

const (
	finalBatch = 500
	// giveUpAfter is how long a session that cannot be computed holds up the
	// removal of its raw rows.
	giveUpAfter = 3 * 24 * time.Hour
	// finalTries is how often a session is computed when the roller is faster.
	finalTries = 3
)

// errOvertaken: the roller wrote the session while it was made final. What it
// wrote is up to date, but not final.
var errOvertaken = errors.New("the roller has computed it meanwhile")

// anyReplica is a leader that always leads: beforeDayGoes may run on two
// replicas at once.
type anyReplica struct{}

func (anyReplica) IsLeader() bool          { return true }
func (anyReplica) OnLeading(func()) func() { return func() {} }

// beforeDayGoes makes the rollups of the sessions with raw rows of a UTC day
// final before the rows are removed (models/ledger.go, "When rollups become
// final"). An error keeps the rows, and it is tried again, for one session no
// longer than giveUpAfter. It runs once for each raw table on Postgres and once
// for both on SQLite, and again when a removal failed or another replica took
// over: then some of the day's rows can already be gone, those of the other
// table or, on SQLite, a part of them. What it did before stays. It returns when
// ctx is done.
func beforeDayGoes(ctx context.Context, db *gorm.DB, day time.Time) error {
	r := newRoller(db, anyReplica{})
	on, err := utcDay(r.db.WithContext(ctx), r.now)
	if err != nil {
		return err
	}
	return r.finalize(ctx, day, on)
}

// utcDay is today by the clock that expired the rows: the database's, or on
// SQLite the replica's.
func utcDay(db *gorm.DB, now func() time.Time) (time.Time, error) {
	if isSQLite(db) {
		return now().UTC().Truncate(24 * time.Hour), nil
	}
	var day time.Time
	err := db.Raw("SELECT (now() AT TIME ZONE 'UTC')::date").Scan(&day).Error
	return day.UTC(), err
}

// finalize makes the sessions with raw rows of day final, on the day on.
func (r *roller) finalize(ctx context.Context, day, on time.Time) error {
	raw := period{to: on}
	// A day's blocks go first. Calls without them, of a session that came after
	// the step for the blocks, are not covered.
	var found []int
	if err := r.db.WithContext(ctx).Raw("SELECT 1 FROM ledger_blocks WHERE called_at >= ? AND called_at < ? LIMIT 1", day, day.AddDate(0, 0, 1)).
		Scan(&found).Error; err != nil {
		return err
	}
	if len(found) == 0 {
		raw.from = day.AddDate(0, 0, 1)
	}
	// Until a pass finds none: more can come while this runs.
	for {
		open, err := openSessions(r.db.WithContext(ctx), day)
		if err != nil {
			return err
		}
		done, err := r.finalizeAll(ctx, open, day, raw)
		if err != nil || done == 0 {
			return err
		}
	}
}

// openSession is a session that is not final. ID is its rollup's, 0 for none.
type openSession struct {
	models.SessionKey
	ID uint
}

// openSessions returns the sessions with calls on day that are not final. It
// reads all calls of the day, so it is not for a page of them.
func openSessions(db *gorm.DB, day time.Time) (open []openSession, err error) {
	err = db.Raw(`SELECT c.app_id, c.user_id, c.session_id, COALESCE(s.id, 0) AS id
		FROM (SELECT DISTINCT app_id, user_id, session_id FROM ledger_calls WHERE called_at >= ? AND called_at < ?) AS c
		LEFT JOIN ledger_session_rollups s ON s.app_id = c.app_id AND s.user_id = c.user_id AND s.session_id = c.session_id
		WHERE s.raw_expired_on IS NULL ORDER BY c.app_id, c.user_id, c.session_id`, day, day.AddDate(0, 0, 1)).Scan(&open).Error
	return open, err
}

// finalizeAll makes sessions final. It returns how many became so. One that fails
// does not stop the others.
func (r *roller) finalizeAll(ctx context.Context, open []openSession, day time.Time, raw period) (done int, err error) {
	var first error
	failed := 0
	for batch := range slices.Chunk(open, finalBatch) {
		rest, err := r.markFinal(ctx, batch, raw.to)
		if err != nil {
			return done, err
		}
		done += len(batch) - len(rest)
		for _, s := range rest {
			ok, why, err := r.finalizeOne(ctx, s.SessionKey, day, raw)
			if err != nil {
				return done, err
			}
			if why != nil {
				first = cmp.Or(first, why)
				failed++
			}
			if ok {
				done++
			}
		}
	}
	if failed > 0 {
		return done, fmt.Errorf("%d sessions could not be made final, the first: %w", failed, first)
	}
	return done, nil
}

// markFinal marks the sessions whose stored rollups are what a last computation
// would give: nothing of them waits for the roller, and none of their raw rows is
// of the day on or later. It returns the others.
func (r *roller) markFinal(ctx context.Context, open []openSession, on time.Time) (rest []openSession, err error) {
	var ids []uint
	for _, s := range open {
		if s.ID != 0 {
			ids = append(ids, s.ID)
		}
	}
	if len(ids) == 0 {
		return open, nil
	}
	db := r.db.WithContext(ctx)
	// The roller deletes a request in the transaction that writes the rollup, so
	// it is not writing one that has none.
	if err := db.Exec(`UPDATE ledger_session_rollups AS s SET raw_expired_on = ? WHERE s.id IN ? AND s.raw_expired_on IS NULL
		AND NOT EXISTS (SELECT 1 FROM ledger_roll_requests q WHERE q.app_id = s.app_id AND q.user_id = s.user_id AND q.session_id = s.session_id)
		AND NOT EXISTS (SELECT 1 FROM ledger_calls l WHERE l.app_id = s.app_id AND l.user_id = s.user_id AND l.session_id = s.session_id AND l.called_at >= ?)`,
		on, ids, on).Error; err != nil {
		return nil, err
	}
	var final []uint
	if err := db.Model(&models.LedgerSessionRollup{}).Where("id IN ? AND raw_expired_on IS NOT NULL", ids).Pluck("id", &final).Error; err != nil {
		return nil, err
	}
	marked := make(map[uint]bool, len(final))
	for _, id := range final {
		marked[id] = true
	}
	for _, s := range open {
		if !marked[s.ID] {
			rest = append(rest, s)
		}
	}
	return rest, nil
}

// finalizeOne computes a session a last time. ok is whether it became final and
// why what kept it from that. An error is the database's, not the session's.
func (r *roller) finalizeOne(ctx context.Context, key models.SessionKey, day time.Time, raw period) (ok bool, why, err error) {
	var req *models.LedgerRollRequest
	for range finalTries {
		if req, err = r.requestFinal(ctx, key, day); err != nil {
			return false, nil, err
		}
		why = guarded(func() (err error) {
			ok, err = r.finalizeSession(ctx, req, raw)
			return err
		})
		if !errors.Is(why, errOvertaken) {
			break
		}
	}
	if ctx.Err() != nil {
		return false, nil, ctx.Err()
	}
	if why != nil {
		ok, why = r.giveUp(ctx, req, day, raw.to, why)
	}
	return ok, why, nil
}

// requestFinal requests the rollups of a session. The last computation goes
// through a request, like the roller's, so that of two results the newer stays.
// One that is there already keeps its QueuedAt.
func (r *roller) requestFinal(ctx context.Context, key models.SessionKey, day time.Time) (*models.LedgerRollRequest, error) {
	db := r.db.WithContext(ctx)
	if err := models.RequestLedgerRoll(db, key, day, r.now()); err != nil {
		return nil, err
	}
	req := &models.LedgerRollRequest{AppID: key.AppID, UserID: key.UserID, SessionID: key.SessionID}
	var stored []models.LedgerRollRequest
	if err := ofSession(db, req).Find(&stored).Error; err != nil {
		return nil, err
	}
	if len(stored) > 0 { // else the roller was faster, and this one matches nothing
		req = &stored[0]
	}
	return req, nil
}

// finalizeSession computes a session from the raw rows of a period and makes it
// final on the period's last day. ok is false when there is nothing to make
// final. No error means that its raw rows can go.
func (r *roller) finalizeSession(ctx context.Context, req *models.LedgerRollRequest, raw period) (ok bool, err error) {
	db := r.db.WithContext(ctx)
	from, err := sessionDaysFrom(db)
	if err != nil {
		return false, err
	}
	got, err := r.rollSession(ctx, req, raw)
	if err != nil {
		return false, err
	}
	if got.session != nil {
		got.session.RawExpiredOn = &raw.to
	}
	if err := r.write(ctx, []rolled{{request: req, rollups: got, from: from}}); err != nil || got.session == nil {
		return false, err
	}
	stored, err := storedSession(db, req)
	if err == nil && (stored == nil || stored.RawExpiredOn == nil) {
		err = errOvertaken
	}
	return err == nil, err
}

// giveUp makes a session final as it is stored, or without a breakdown, when it
// has failed for giveUpAfter and its rows have been past the retention for as
// long; else it returns why. Without that, one session would keep the raw rows
// of all.
func (r *roller) giveUp(ctx context.Context, req *models.LedgerRollRequest, day, on time.Time, why error) (ok bool, err error) {
	days, err := retentionDays(ctx, r.db)
	if err != nil {
		return false, errors.Join(why, err)
	}
	// The request is as old as the first attempt since the last success.
	now := r.now()
	if req.QueuedAt.IsZero() || now.Sub(req.QueuedAt) < giveUpAfter || now.Before(day.AddDate(0, 0, 1+days).Add(expiryGrace+giveUpAfter)) {
		return false, why
	}
	kept, gone := false, false
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockUser(tx, req.AppID, req.UserID); err != nil {
			return err
		}
		res := ofSession(tx, req).Where("queued_at = ?", req.QueuedAt).Delete(&models.LedgerRollRequest{})
		if gone = res.RowsAffected > 0; res.Error != nil || !gone {
			return res.Error // the roller has succeeded meanwhile
		}
		res = ofSession(tx.Model(&models.LedgerSessionRollup{}), req).Where("raw_expired_on IS NULL").UpdateColumn("raw_expired_on", on)
		if kept = res.RowsAffected > 0; kept || res.Error != nil {
			return res.Error
		}
		var first []models.LedgerCall
		if err := ofSession(tx, req).Order("called_at, call_id").Limit(1).Find(&first).Error; err != nil || len(first) == 0 {
			return err
		}
		at := first[0].CalledAt.UTC()
		empty := &models.LedgerSessionRollup{AppID: req.AppID, UserID: req.UserID, SessionID: req.SessionID, StartedAt: at, EndedAt: at, UpdatedAt: now.UTC(), RawExpiredOn: &on}
		empty.Usage = []models.LedgerUsage{}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(empty).Error
	})
	if err != nil || !gone {
		return false, errors.Join(why, err)
	}
	metrics.RecordLedgerSessionGivenUp()
	what := "its rollups stay as last computed"
	if !kept {
		what = "it has no breakdown"
	}
	logger.Errorf("Context ledger: a session of App %d could not be computed for %s and its raw rows expire; %s: %v", req.AppID, giveUpAfter, what, why)
	return true, nil
}

// recount is what is stored of a final session with its calls counted again.
// All else stays.
func recount(db *gorm.DB, req *models.LedgerRollRequest, stored *models.LedgerSessionRollup, limit sizeLimit) (out rollups, err error) {
	records, over, err := loadRecords(db, req, limit)
	if err != nil || len(records) == 0 {
		return out, err
	}
	var turns []models.LedgerTurnRollup
	if err := ofSession(db, req).Order("started_at, id").Find(&turns).Error; err != nil {
		return out, err
	}
	var shares []models.LedgerSessionDay
	if err := ofSession(db, req).Find(&shares).Error; err != nil {
		return out, err
	}
	slices.SortFunc(records, func(a, b models.LLMChatRecord) int {
		return cmp.Or(a.TimeStamp.Compare(b.TimeStamp), cmp.Compare(a.ID, b.ID))
	})

	days := map[dayKey]*models.LedgerDailyRollup{}
	for _, s := range shares {
		mergeDay(days, models.LedgerDailyRollup{
			Day: s.Day.UTC(), UserID: s.UserID, AppID: s.AppID, ProjectID: s.ProjectID, TeamID: s.TeamID, AgentType: s.AgentType,
			LLMID: s.LLMID, Model: s.Model, CategoryID: s.CategoryID, Tool: s.Tool, Currency: s.Currency,
			CoveredCalls: s.CoveredCalls, LedgerAmounts: s.LedgerAmounts,
		})
	}
	at := map[string]int{}
	for i := range turns {
		turns[i].ID, turns[i].Calls = 0, 0
		at[turns[i].TurnID] = i
	}
	ids := laterTurns(records, at)
	for i := range records {
		rec := &records[i]
		seen := moment(rec.TimeStamp)
		n, ok := at[ids[i]]
		if !ok {
			n = len(turns)
			at[ids[i]] = n
			turn := models.LedgerTurnRollup{AppID: req.AppID, UserID: req.UserID, SessionID: req.SessionID, TurnID: ids[i], StartedAt: seen, EndedAt: seen}
			turn.Usage = []models.LedgerUsage{}
			turns = append(turns, turn)
		}
		turns[n].Calls++
		if seen.After(turns[n].EndedAt) {
			turns[n].EndedAt = seen
		}
		day := dayOf(rec)
		day.CategoryID, day.Calls = contextledger.CategoryNone, 1
		mergeDay(days, day)
	}
	session := *stored
	session.Calls, session.Turns = int64(len(records)), int64(len(turns))
	if end := moment(records[len(records)-1].TimeStamp); end.After(session.EndedAt) {
		session.EndedAt = end
	}
	out = rollups{session: &session, turns: turns, days: sortedDays(days)}
	if over {
		err = addLater(db, req, records, &out)
	}
	return out, err
}

// laterTurns are the turns of the records of a final session, in order of time.
// They follow ledger.turns, but where the harness names none, the prompts that
// start one are known only for the stored turns: they have the id of their first
// call. Later calls belong to the last one.
func laterTurns(records []models.LLMChatRecord, stored map[string]int) []string {
	out := make([]string, len(records))
	var turn string
	leading := 0
	for i := range records {
		studio := "studio-" + strconv.FormatUint(uint64(records[i].ID), 10)
		if _, ok := stored[studio]; ok {
			turn = studio
		}
		turn = cmp.Or(records[i].TurnID, turn)
		if out[i] = turn; turn == "" {
			leading = i + 1
		}
	}
	first := turn
	if leading < len(out) {
		first = out[leading]
	} else if first == "" {
		first = "studio-" + strconv.FormatUint(uint64(records[0].ID), 10)
	}
	for i := range leading {
		out[i] = first
	}
	return out
}
