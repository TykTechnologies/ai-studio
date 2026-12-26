package proxy

import (
	"context"
	"sync/atomic"
	"time"
)

// outerStreamGrace is how much later than the inner hop, which owns the stream
// limits (limitStream), the outer hop of a bridge gives up on a stream. It is
// a backstop: with both at once, chance would decide which of them ends the
// stream, and what is recorded.
const outerStreamGrace = 5 * time.Second

// outerStream is a streamed request on the outer hop of a bridge, with every
// failover attempt at it.
type outerStream struct {
	context.Context
	cancel context.CancelFunc
	endsAt time.Time // StreamMaxDuration, for all attempts together
}

func (p *Proxy) newOuterStream(ctx context.Context) *outerStream {
	s := &outerStream{endsAt: time.Now().Add(p.config.streamMaxDuration())}
	s.Context, s.cancel = context.WithDeadline(ctx, s.endsAt.Add(outerStreamGrace))
	return s
}

// over reports that there is no time, or no client, for another attempt.
func (s *outerStream) over() bool {
	return s.Err() != nil || !time.Now().Before(s.endsAt)
}

// streamAttempt is one attempt at an outerStream, and the context it runs in.
// Its timeout, if it has one, holds until the first output for the client:
// after that only the stream limits do.
type streamAttempt struct {
	context.Context
	cancel  context.CancelFunc
	endsAt  time.Time
	timer   *time.Timer // nil: no timeout
	output  bool
	expired atomic.Bool
}

// attempt starts an attempt with the timeout, 0 for none. Without one, a
// vendor that sends nothing is left to the inner hop's idle limit. Call cancel
// when the attempt is over.
func (s *outerStream) attempt(timeout time.Duration) *streamAttempt {
	ctx, cancel := context.WithCancel(s.Context)
	a := &streamAttempt{Context: ctx, cancel: cancel, endsAt: s.endsAt}
	if timeout > 0 {
		a.timer = time.AfterFunc(timeout, func() {
			// Set before the inner hop sees its caller hang up.
			a.expired.Store(ctx.Err() == nil)
			cancel()
		})
		context.AfterFunc(ctx, func() { a.timer.Stop() })
	}
	return a
}

// Err is DeadlineExceeded when the attempt's timeout ended it, as it is for a
// context with that deadline.
func (a *streamAttempt) Err() error {
	err := a.Context.Err()
	if err != nil && a.expired.Load() {
		return context.DeadlineExceeded
	}
	return err
}

// beginOutput is called before output of the attempt goes to the client. It
// ends the attempt's timeout, or reports false when that has already passed:
// then nothing may be sent, as the next attempt may answer.
func (a *streamAttempt) beginOutput() bool {
	if a.output {
		return true
	}
	if a.timer != nil && !a.timer.Stop() {
		<-a.Done() // the timer is ending it, if it has not yet
		return false
	}
	a.output = true
	return true
}
