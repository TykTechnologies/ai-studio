package analytics

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
)

const (
	// sessionWriteInterval is how often collected sessions are written.
	sessionWriteInterval = time.Second
	// sessionWriteSize is how many sessions one transaction writes.
	sessionWriteSize = 500
	// maxPendingSessions bounds the sessions kept while the database fails.
	maxPendingSessions = 10_000
	// sessionFlushTime bounds the last write of a stopped handler. It is less
	// than stopWait.
	sessionFlushTime  = 4 * time.Second
	sessionFlushRetry = 50 * time.Millisecond // doubled every time
)

// sessionQueue is the sessions of stored records whose work units are still
// to be written.
type sessionQueue struct {
	mu      sync.Mutex
	pending models.SessionBatch
	closed  bool // the last write has begun
	failing bool // a passing error was logged; the session writer's own
}

// queueSessions leaves the sessions of stored records to the session writer.
// It never waits for the database.
func (h *DatabaseHandler) queueSessions(records []*models.LLMChatRecord) {
	q := &h.sessions
	refused := map[models.SessionKey]bool{}
	q.mu.Lock()
	for _, rec := range records {
		key, ok := models.SessionKeyOf(rec)
		if !ok {
			continue
		}
		if q.closed || (q.pending.Len() >= maxPendingSessions && !q.pending.Has(key)) {
			refused[key] = true
			continue
		}
		q.pending.Add(rec)
	}
	q.mu.Unlock()
	if len(refused) > 0 {
		h.sessionsLost(len(refused), errors.New("too many sessions wait to be written, or recording has stopped"))
	}
}

// take empties the queue; last also closes it.
func (q *sessionQueue) take(last bool) *models.SessionBatch {
	q.mu.Lock()
	defer q.mu.Unlock()
	b := q.pending
	q.pending = models.SessionBatch{}
	q.closed = q.closed || last
	return &b
}

// putBack returns sessions that could not be written yet.
func (q *sessionQueue) putBack(b *models.SessionBatch) {
	q.mu.Lock()
	defer q.mu.Unlock()
	b.Merge(&q.pending)
	q.pending = *b
}

// sessionWorker writes the queued sessions every sessionWriteInterval until
// the handler stops; flushSessions then writes the rest. It is a writer of its
// own, so a database that refuses or blocks session rows does not delay the
// records.
func (h *DatabaseHandler) sessionWorker() {
	t := time.NewTicker(sessionWriteInterval)
	defer t.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-t.C:
		}
		left, err := h.writeSessions(context.Background(), h.sessions.take(false))
		if left.Len() > 0 {
			h.sessions.putBack(left)
			if !h.sessions.failing {
				logger.Log.Warn().Str("error", sanitizeError(err)).Int("sessions", left.Len()).Msg("Agent sessions not recorded yet; trying again")
			}
		}
		h.sessions.failing = left.Len() > 0
	}
}

// flushSessions writes the last sessions of a stopped handler, once the
// analytics writer has returned and can add no more.
func (h *DatabaseHandler) flushSessions() {
	ctx, cancel := context.WithTimeout(context.Background(), sessionFlushTime)
	defer cancel()
	select {
	case <-h.recordsDone:
	case <-ctx.Done():
	}
	left, err := h.writeSessions(ctx, h.sessions.take(true))
	for delay := sessionFlushRetry; left.Len() > 0 && ctx.Err() == nil; delay *= 2 {
		select {
		case <-time.After(delay):
			left, err = h.writeSessions(ctx, left)
		case <-ctx.Done():
		}
	}
	if left.Len() > 0 {
		h.sessionsLost(left.Len(), err)
	}
}

// writeSessions writes b and returns the sessions to try again after a passing
// error, with that error. A session the database refuses is lost by itself:
// it is logged and counted. The spend is stored all the same, and the
// session's next call makes its unit and link again, but one with no later
// call stays out of the session list.
func (h *DatabaseHandler) writeSessions(ctx context.Context, b *models.SessionBatch) (*models.SessionBatch, error) {
	// Not held: this is a loop, which tries again.
	db := dbhold.Unheld(h.db).WithContext(ctx)
	left := &models.SessionBatch{}
	parts := b.Split(sessionWriteSize)
	lost := 0
	var lostErr error
	for i := 0; i < len(parts); i++ {
		err := parts[i].Record(db)
		switch {
		case err == nil:
		case passingError(err) || ctx.Err() != nil:
			for _, p := range parts[i:] {
				left.Merge(p)
			}
			h.sessionsLost(lost, lostErr)
			return left, err
		case parts[i].Len() > 1:
			parts = append(parts, parts[i].Split(1)...)
		default:
			lost, lostErr = lost+1, err
		}
	}
	h.sessionsLost(lost, lostErr)
	return left, nil
}

func (h *DatabaseHandler) sessionsLost(sessions int, err error) {
	if sessions == 0 {
		return
	}
	metrics.RecordAgentSessionsNotRecorded(h.ctx, sessions)
	logger.Log.Warn().Str("error", sanitizeError(err)).Int("sessions", sessions).Msg("Agent sessions not recorded")
}

// passingError reports whether a write may succeed when it is tried again: the
// database was unavailable or locked, or Postgres reports a deadlock or
// serialization failure (class 40), a lock not available (55), resources (53)
// or a server going away (57, but not a statement it cancelled for taking too
// long).
func passingError(err error) bool {
	if dbhold.IsUnavailable(err) || isLockedError(err) {
		return true
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code == "57014" {
		return false
	}
	switch pgErr.Code[:min(2, len(pgErr.Code))] {
	case "40", "53", "55", "57":
		return true
	}
	return false
}
