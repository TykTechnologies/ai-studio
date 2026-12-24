package models

import (
	"cmp"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

const (
	// LedgerToolLimit is how many tool names a rollup keeps apart.
	LedgerToolLimit = 200
	// LedgerOtherTools is the name of all others together. A client's tool of
	// that name gets another one.
	LedgerOtherTools = "(other tools)"
	// LedgerRollDelay is how long a session waits for its rollups after a change,
	// so that one with a call every few seconds is not computed for each.
	LedgerRollDelay = 3 * time.Minute
)

// LedgerRollRequest is a session whose rollups are out of date, or, with
// SessionID "", an App and user's calls that have an agent type and no session.
// It is written with the rows that made it so, in their transaction, and deleted
// with the rollups that have them.
type LedgerRollRequest struct {
	AppID     uint   `gorm:"primaryKey;autoIncrement:false"`
	UserID    uint   `gorm:"primaryKey;autoIncrement:false"` // the resolved user, 0 for none
	SessionID string `gorm:"primaryKey;type:varchar(255)"`
	// Changes counts what came since QueuedAt. The roller deletes a row only as
	// it read it.
	Changes  int64     `gorm:"not null"`
	QueuedAt time.Time `gorm:"not null;index"`
	DueAt    time.Time `gorm:"not null;index"`
	// SinceDay is the first UTC day with something new.
	SinceDay time.Time `gorm:"not null;type:date"`
}

// TableName pins the table name.
func (LedgerRollRequest) TableName() string { return "ledger_roll_requests" }

// The rollups have the calls of a session and those with an agent type, never
// the gateway's own (InteractionType.OwnCall). rollKey is that rule for a
// record, Records in SQL.

// rollKey is the request a record belongs to; ok is false when no rollup has it.
func rollKey(r *LLMChatRecord) (key SessionKey, ok bool) {
	key = SessionKey{AppID: r.AppID, SessionID: r.SessionID}
	if r.IdentityUserID != nil {
		key.UserID = *r.IdentityUserID
	}
	return key, r.AppID != 0 && !r.InteractionType.OwnCall() && (r.SessionID != "" || r.AgentTypeID != "")
}

// Records selects the chat records that belong to the request.
func (r *LedgerRollRequest) Records(db *gorm.DB) *gorm.DB {
	q := db.Model(&LLMChatRecord{}).
		Where("app_id = ?", r.AppID).Where(NotOwnCallSQL(""))
	if r.UserID == 0 {
		q = q.Where("identity_user_id IS NULL OR identity_user_id = 0")
	} else {
		q = q.Where("identity_user_id = ?", r.UserID)
	}
	if r.SessionID == "" {
		return q.Where("(session_id IS NULL OR session_id = '') AND agent_type_id <> ''")
	}
	return q.Where("session_id = ? AND session_id <> ''", r.SessionID) // <> '': the index is partial
}

// LedgerEnabled reports whether the ledger is switched on.
func LedgerEnabled(db *gorm.DB) (bool, error) {
	var on []bool
	err := db.Model(&LedgerSettings{}).Where("id = ?", 1).Pluck("enabled", &on).Error
	return len(on) > 0 && on[0], err
}

// RequestLedgerRolls requests the rollups of the sessions that records and
// calls belong to, in tx, which stores them. Every writer takes the rows in the
// same order, so that two do not deadlock.
func RequestLedgerRolls(tx *gorm.DB, records []*LLMChatRecord, calls []*LedgerCallRows, now time.Time) error {
	days := map[SessionKey]time.Time{}
	add := func(key SessionKey, at time.Time) {
		day := at.UTC().Truncate(24 * time.Hour)
		if have, ok := days[key]; !ok || day.Before(have) {
			days[key] = day
		}
	}
	for _, r := range records {
		if r == nil {
			continue
		}
		if key, ok := rollKey(r); ok {
			add(key, r.TimeStamp)
		}
	}
	for _, c := range calls {
		if c.Call.AppID != 0 {
			add(SessionKey{c.Call.AppID, c.Call.UserID, c.Call.SessionID}, c.Call.CalledAt)
		}
	}
	return requestRolls(tx, days, now)
}

// RequestLedgerRoll requests the rollups of one session, as if it had got
// something new on day.
func RequestLedgerRoll(tx *gorm.DB, key SessionKey, day, now time.Time) error {
	return requestRolls(tx, map[SessionKey]time.Time{key: day}, now)
}

func requestRolls(tx *gorm.DB, days map[SessionKey]time.Time, now time.Time) error {
	if len(days) == 0 {
		return nil
	}
	now = now.UTC().Truncate(time.Microsecond)
	rows := make([]LedgerRollRequest, 0, len(days))
	for key, day := range days {
		rows = append(rows, LedgerRollRequest{AppID: key.AppID, UserID: key.UserID, SessionID: key.SessionID,
			Changes: 1, QueuedAt: now, DueAt: now.Add(LedgerRollDelay), SinceDay: day})
	}
	slices.SortFunc(rows, func(a, b LedgerRollRequest) int {
		return cmp.Or(cmp.Compare(a.AppID, b.AppID), cmp.Compare(a.UserID, b.UserID), cmp.Compare(a.SessionID, b.SessionID))
	})
	return tx.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "app_id"}, {Name: "user_id"}, {Name: "session_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"changes": gorm.Expr("ledger_roll_requests.changes + 1"),
			"since_day": gorm.Expr("CASE WHEN excluded.since_day < ledger_roll_requests.since_day " +
				"THEN excluded.since_day ELSE ledger_roll_requests.since_day END"),
		}),
	}).CreateInBatches(rows, 200).Error
}
