package analytics

import (
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// storeChatRecords inserts records and requests the context ledger's rollups of
// their sessions. It can run again after an attempt that was rolled back.
func (h *DatabaseHandler) storeChatRecords(records []*models.LLMChatRecord) error {
	for _, r := range records {
		if r != nil { // that attempt assigned ids, which other records can have by now
			r.ID, r.Model.ID = 0, 0
		}
	}
	on := false
	if h.ledgerRollups {
		var err error
		if on, err = models.LedgerEnabled(h.db); err != nil {
			logRollsNotRequested(err, records, nil)
		}
	}
	repositories := repositoryIDs(records)
	// One transaction in every case, whatever the settings of a host's database: a
	// repeated attempt must not find some of the records stored.
	return h.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.CreateInBatches(records, 100).Error; err != nil {
			return err
		}
		if err := h.repositories.hold(tx, repositories); err != nil || !on {
			return err
		}
		tryRolls(tx, records, nil, func(sp *gorm.DB) error {
			return models.RequestLedgerRolls(sp, records, nil, time.Now())
		})
		return nil
	})
}

// requestLedgerRolls requests the rollups that records and calls change, in the
// transaction that stores them. It writes nothing while the ledger is off.
func (h *DatabaseHandler) requestLedgerRolls(tx *gorm.DB, records []*models.LLMChatRecord, calls []*models.LedgerCallRows, now time.Time) {
	if !h.ledgerRollups {
		return
	}
	tryRolls(tx, records, calls, func(sp *gorm.DB) error {
		if on, err := models.LedgerEnabled(sp); err != nil || !on {
			return err
		}
		return models.RequestLedgerRolls(sp, records, calls, now)
	})
}

// tryRolls runs request in a savepoint. When it fails, tx keeps what it has: a
// rollup that is out of date is no reason to lose spend. It stays so until the
// session's next call. If there is none, that is how the rollup becomes final.
func tryRolls(tx *gorm.DB, records []*models.LLMChatRecord, calls []*models.LedgerCallRows, request func(*gorm.DB) error) {
	if err := tx.Transaction(request); err != nil {
		logRollsNotRequested(err, records, calls)
	}
}

func logRollsNotRequested(err error, records []*models.LLMChatRecord, calls []*models.LedgerCallRows) {
	sessions := map[models.SessionKey]bool{}
	for _, r := range records {
		if key, ok := models.SessionKeyOf(r); ok && !r.InteractionType.OwnCall() {
			sessions[key] = true
		}
	}
	for _, c := range calls {
		sessions[models.SessionKey{AppID: c.Call.AppID, UserID: c.Call.UserID, SessionID: c.Call.SessionID}] = true
	}
	logger.Log.Warn().Str("error", sanitizeError(err)).Int("sessions", len(sessions)).Msg("Context ledger: rollups not requested, the calls are stored")
}
