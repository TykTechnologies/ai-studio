package analytics

import (
	"errors"
	"math/rand"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
)

const (
	sessionAttempts   = 4
	sessionRetryDelay = 50 * time.Millisecond // doubled every time, plus jitter
)

// recordSessions extends the work units of the sessions stored records belong
// to. It is idempotent, so a passing database error is tried again. What still
// fails is logged and counted: the spend is stored, and a session's next call
// makes its unit and link again, but a session with no later call stays out
// of the session list, and one with a later call seems to have started then.
func (h *DatabaseHandler) recordSessions(records []*models.LLMChatRecord) {
	var err error
	for attempt := range sessionAttempts {
		if attempt > 0 {
			delay := sessionRetryDelay<<(attempt-1) + time.Duration(rand.Int63n(int64(sessionRetryDelay)))
			select {
			case <-time.After(delay):
			case <-h.ctx.Done():
				h.sessionsLost(records, err)
				return
			}
		}
		// SQLite's lock errors are retried in here.
		err = h.createRecordWithRetry(func() error { return models.RecordSessions(h.db, records) })
		if err == nil {
			return
		}
		if !h.passingError(err) {
			break
		}
	}
	h.sessionsLost(records, err)
}

func (h *DatabaseHandler) sessionsLost(records []*models.LLMChatRecord, err error) {
	sessions := map[models.SessionKey]bool{}
	for _, rec := range records {
		if key, ok := models.SessionKeyOf(rec); ok {
			sessions[key] = true
		}
	}
	metrics.RecordAgentSessionsNotRecorded(h.ctx, len(sessions))
	logger.Log.Warn().Str("error", sanitizeError(err)).Int("sessions", len(sessions)).Msg("Agent sessions not recorded")
}

// passingError reports whether a Postgres error may be gone on the next try:
// a deadlock or serialization failure (class 40), a lock not available (55),
// resources (53), a server going away (57), or the connection. The server's
// own errors always come as a PgError (gorm does not translate them here), so
// anything else counts as the connection's; the few retries bound the cost of
// a wrong guess.
func (h *DatabaseHandler) passingError(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code[:min(2, len(pgErr.Code))] {
		case "08", "40", "53", "55", "57":
			return true
		}
		return false
	}
	return h.db.Dialector.Name() == "postgres"
}
