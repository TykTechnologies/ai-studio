package analytics

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
)

const (
	// sessionWriteInterval is how often collected sessions are written.
	sessionWriteInterval = time.Second
	// sessionWriteSize is how many sessions one transaction writes.
	sessionWriteSize = 500
	// maxPendingSessions bounds the sessions kept while the database fails or
	// many edges send at once, those being written included. It is about 15 MB.
	maxPendingSessions = 50_000
	// maxFailedSessionWrites is how many writes of one pass may fail before it
	// ends. Finding one refused session among sessionWriteSize takes ten.
	maxFailedSessionWrites = 40
	// maxTimedOutSessionWrites is how many of them may be statement timeouts,
	// which can take long. The next pass goes on with smaller writes.
	maxTimedOutSessionWrites = 3
	// sessionFlushTime is how long a handler goes on writing sessions once it
	// is stopped, and sessionFlushGrace how long after that it waits for a
	// write to return. Together they are less than stopWait.
	sessionFlushTime  = 4 * time.Second
	sessionFlushGrace = 500 * time.Millisecond
	sessionFlushRetry = 50 * time.Millisecond // doubled every time
)

// sessionQueue is the sessions of stored records whose work units are still
// to be written.
type sessionQueue struct {
	flushTime time.Duration // sessionFlushTime, but for tests

	mu      sync.Mutex
	pending models.SessionBatch
	// writing is what take has given out, and unwritten how many of its
	// sessions are neither stored nor lost yet.
	writing   models.SessionBatch
	unwritten int
	err       error // of the last write
	closed    bool  // nothing is written any more
	refusing  bool  // a warning about refused sessions was logged

	// The session writer's own.
	failing bool // a warning about failed writes was logged
	size    int  // of the next pass's writes after timeouts, 0 for sessionWriteSize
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
		full := q.pending.Len()+q.writing.Len() >= maxPendingSessions
		if q.closed || full && !q.pending.Has(key) && !q.writing.Has(key) {
			refused[key] = true
			continue
		}
		q.pending.Add(rec)
	}
	warn := len(refused) > 0 && !q.refusing
	q.refusing = q.refusing || warn
	q.mu.Unlock()
	metrics.RecordAgentSessionsNotRecorded(h.ctx, len(refused))
	if warn {
		logger.Log.Warn().Int("sessions", len(refused)).
			Msg("Agent sessions not recorded: too many wait to be written, or recording has stopped. Further ones are only counted")
	}
}

// take empties the queue. The sessions it returns count towards the limit
// until putBack.
func (q *sessionQueue) take() *models.SessionBatch {
	q.mu.Lock()
	defer q.mu.Unlock()
	b := q.pending
	q.pending = models.SessionBatch{}
	q.writing, q.unwritten = b, b.Len()
	return &b
}

// done notes that n of the sessions taken were stored or lost.
func (q *sessionQueue) done(n int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.unwritten -= n
}

// putBack ends a write that take began. left is the sessions to be written
// again, because of err. It returns how many now wait, those queued in the
// meantime included.
func (q *sessionQueue) putBack(left *models.SessionBatch, err error) (waiting int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.writing, q.unwritten, q.err = models.SessionBatch{}, 0, err
	if q.closed {
		return 0 // they are counted as lost already
	}
	if left.Len() == 0 {
		q.refusing = false
	}
	left.Merge(&q.pending)
	q.pending = *left
	return q.pending.Len()
}

// drop gives up the sessions being written and, with all, those waiting too,
// and takes no more. It returns how many.
func (q *sessionQueue) drop(all bool) (sessions int, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	sessions = q.unwritten
	q.writing, q.unwritten = models.SessionBatch{}, 0
	if all {
		sessions += q.pending.Len()
		q.pending, q.closed = models.SessionBatch{}, true
	}
	return sessions, q.err
}

// startSessionWriter starts the writer of the queued sessions, which calls
// stopped once it writes no more. It is a writer of its own, so a database that
// refuses or blocks session rows does not delay the records.
//
// The handler's end also ends a write that is waiting for the database. What
// is left by then has flushTime from that moment, however long that write
// takes to return: SQLite waits for its lock all the same, but nothing is
// committed after the deadline. Sessions not written by then are lost.
func (h *DatabaseHandler) startSessionWriter(stopped func()) {
	q := &h.sessions
	q.flushTime = sessionFlushTime
	flush, end := context.WithCancel(context.Background())
	expired := make(chan struct{})
	context.AfterFunc(h.ctx, func() {
		time.AfterFunc(q.flushTime, func() {
			end()
			time.AfterFunc(sessionFlushGrace, func() { close(expired) })
		})
	})
	written := make(chan struct{})
	go func() {
		defer close(written)
		safe.Loop("agent session writer", h.ctx.Done(), h.sessionWorker, safe.AfterPanic(func() {
			// Not tried again: they may be why it panicked.
			lost, _ := q.drop(false)
			h.sessionsLost(lost, errors.New("the session writer panicked"))
		}))
		safe.Call("agent session writer (last write)", func() { h.flushSessions(flush) })
	}()
	go func() {
		defer stopped()
		select {
		case <-written:
		case <-expired:
		}
		h.sessionsLost(q.drop(true))
	}()
}

// sessionWorker writes the queued sessions every sessionWriteInterval until
// the handler stops.
func (h *DatabaseHandler) sessionWorker() {
	t := time.NewTicker(sessionWriteInterval)
	defer t.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-t.C:
		}
		waiting, err := h.writeQueued(h.ctx)
		if h.ctx.Err() != nil {
			return // flushSessions goes on
		}
		if err != nil && !h.sessions.failing {
			logger.Log.Warn().Str("error", sanitizeError(err)).Int("sessions", waiting).Msg("Agent sessions not recorded yet; trying again")
		}
		h.sessions.failing = err != nil
	}
}

// flushSessions writes the last sessions of a stopped handler until ctx ends,
// once the analytics writer has returned and can add no more.
func (h *DatabaseHandler) flushSessions(ctx context.Context) {
	select {
	case <-h.recordsDone:
	case <-ctx.Done():
	}
	for delay := sessionFlushRetry; ctx.Err() == nil; delay *= 2 {
		if waiting, _ := h.writeQueued(ctx); waiting == 0 {
			return
		}
		select {
		case <-time.After(delay):
		case <-ctx.Done():
		}
	}
}

// writeQueued writes the queued sessions once. It returns how many wait now,
// and the error some are to be tried again for.
func (h *DatabaseHandler) writeQueued(ctx context.Context) (waiting int, err error) {
	left, err := h.writeSessions(ctx, h.sessions.take())
	return h.sessions.putBack(left, err), err
}

// writeSessions writes b, which take returned, and returns the sessions to try
// again later and the error they are left for.
//
// When a write may have failed because of a session in it, its halves are tried
// at once, down to the one session, which is lost: it is logged and counted.
// The spend is stored all the same, and the session's next call makes its unit
// and link again, but one with no later call stays out of the session list. Any
// other error ends the pass, as the next write would fail like it.
//
// Timeouts end the pass early. The size reached is kept for the next one, so
// that a session which is slow on its own is still found.
func (h *DatabaseHandler) writeSessions(ctx context.Context, b *models.SessionBatch) (left *models.SessionBatch, err error) {
	// Not held: this is a loop, which tries again.
	db := dbhold.Unheld(h.db).WithContext(ctx)
	size := h.sessions.size
	if size == 0 {
		size = sessionWriteSize
	}
	h.sessions.size = 0
	parts := b.Split(size)
	lost, failed, timeouts := 0, 0, 0
	var lostErr error
	defer func() { h.sessionsLost(lost, lostErr) }()
	for len(parts) > 0 {
		part := parts[0]
		if err = part.Record(db); err == nil {
			h.sessions.done(part.Len())
			parts = parts[1:]
			continue
		}
		if failed++; ctx.Err() != nil || !sessionMayBeWhy(err) || failed == maxFailedSessionWrites {
			break
		}
		if half := (part.Len() + 1) / 2; part.Len() > 1 {
			if timedOut(err) {
				h.sessions.size = half
				if timeouts++; timeouts == maxTimedOutSessionWrites {
					break
				}
			}
			parts = append(part.Split(half), parts[1:]...)
			continue
		}
		h.sessions.done(1)
		lost, lostErr = lost+1, err
		parts = parts[1:]
		if timedOut(err) {
			h.sessions.size = 0 // it was this session
			break               // the others may take as long
		}
	}
	left = &models.SessionBatch{}
	if len(parts) == 0 {
		return left, nil
	}
	for _, p := range parts {
		left.Merge(p)
	}
	return left, err
}

func (h *DatabaseHandler) sessionsLost(sessions int, err error) {
	if sessions == 0 {
		return
	}
	metrics.RecordAgentSessionsNotRecorded(h.ctx, sessions)
	logger.Log.Warn().Str("error", sanitizeError(err)).Int("sessions", sessions).Msg("Agent sessions not recorded")
}

// sessionMayBeWhy reports whether a write may have failed because of a session
// in it, and not of the database or its schema. An unknown error may be one: a
// session that fails every write must not hold up the others for good.
func sessionMayBeWhy(err error) bool {
	if dbhold.IsUnavailable(err) || isLockedError(err) {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code[:min(2, len(pgErr.Code))] {
		case "22", "23", "54": // a value, a constraint, a size limit
			return true
		}
		return timedOut(err)
	}
	for _, s := range []string{"no such table", "no such column", "has no column named", "readonly database", "disk"} {
		if strings.Contains(err.Error(), s) {
			return false
		}
	}
	return true
}

// timedOut reports whether Postgres cancelled a statement that took too long.
// Fewer sessions may take less.
func timedOut(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "57014"
}
