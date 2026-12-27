package notifications

import (
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/TykTechnologies/midsommar/v2/logger"
)

const (
	// EmailQueueSize bounds the emails waiting for the worker; past it an
	// email is dropped and logged.
	EmailQueueSize = 256
	// EmailSendTimeout is how long the worker waits for one email. The
	// mail library's own 10 s timeout does not cover the server's greeting,
	// so a server that accepts the connection and never greets would hold
	// the send forever; the worker gives up on it and goes on.
	EmailSendTimeout = time.Minute
)

// EmailQueue sends emails off the caller's path, with a worker of its own and
// from a bounded queue, so an SMTP server that is slow or never answers delays
// only the emails. When the queue is full the email is dropped and logged, as
// a failed send is. The worker waits a limited time for a send; past it the
// send is abandoned and logged, and while it is still running the emails taken
// from the queue are dropped, so at most one send is ever left behind.
type EmailQueue struct {
	mail     chan queuedEmail
	done     chan struct{} // stops the worker
	stopOnce sync.Once
	queued   sync.WaitGroup // the emails not sent yet
	timeout  time.Duration
}

type queuedEmail struct {
	notificationID string
	userID         uint
	send           func() error
}

func (m queuedEmail) warn() *zerolog.Event {
	return logger.Log.Warn().Str("notification_id", m.notificationID).Uint("user_id", m.userID)
}

// NewEmailQueue starts the worker of a queue for size emails that waits
// timeout for each (EmailQueueSize, EmailSendTimeout).
func NewEmailQueue(size int, timeout time.Duration) *EmailQueue {
	q := &EmailQueue{mail: make(chan queuedEmail, size), done: make(chan struct{}), timeout: timeout}
	go q.run()
	return q
}

// Stop stops the worker: emails still queued are not sent. Only a send that is
// already running, or abandoned, finishes on its own when the SMTP exchange
// ends.
func (q *EmailQueue) Stop() {
	q.stopOnce.Do(func() { close(q.done) })
}

// Add queues the email of a notification to a user; send sends it.
func (q *EmailQueue) Add(notificationID string, userID uint, send func() error) {
	m := queuedEmail{notificationID, userID, send}
	q.queued.Add(1)
	select {
	case q.mail <- m:
	default:
		q.queued.Done()
		m.warn().Msg("Notification email dropped: the email queue is full (is the SMTP server answering?)")
	}
}

// Wait waits until every queued email was sent, abandoned or dropped (tests).
func (q *EmailQueue) Wait() { q.queued.Wait() }

func (q *EmailQueue) run() {
	// abandoned is closed when the send given up on ends (nil: none).
	var abandoned chan struct{}
	for {
		select {
		case <-q.done:
			return
		case m := <-q.mail:
			// With both ready, select picks at random: ask again.
			select {
			case <-q.done:
				q.queued.Done()
				return
			default:
			}
			q.sendOne(m, &abandoned)
			q.queued.Done()
		}
	}
}

// sendOne sends m and waits the timeout for it, unless an abandoned send
// is still running: then m is dropped.
func (q *EmailQueue) sendOne(m queuedEmail, abandoned *chan struct{}) {
	if *abandoned != nil {
		select {
		case <-*abandoned:
			*abandoned = nil
		default:
			m.warn().Msg("Notification email dropped: an earlier send to the SMTP server has not finished")
			return
		}
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		if err := m.send(); err != nil {
			m.warn().Err(err).Msg("Notification email not sent")
		}
	}()
	timer := time.NewTimer(q.timeout)
	defer timer.Stop()
	select {
	case <-finished:
	case <-timer.C:
		*abandoned = finished
		m.warn().Dur("timeout", q.timeout).Msg("Notification email abandoned: the SMTP server did not answer in time")
	case <-q.done:
	}
}
