package proxy

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// limitSending replaces the server's write deadline on the LLM routes. That
// one runs from the start of the request, so it cut off a stream, or a call
// that waits long for its vendor, however well both sides kept up. The wait
// for the vendor has limits of its own (LLMTimeout, streamLimits); here a
// deadline runs only while bytes go to the client. The client has the write
// timeout to take what is sent up to the next flush: a stream can last longer
// in all, an answer sent without a flush can't.
//
// It is part of Handler, so it also holds on a host's server that has no write
// timeout. The other routes keep that server's deadline, and so does a writer
// that can't set one.
func (p *Proxy) limitSending(next http.Handler, unifiedPrefix string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isHopPath(r.URL.Path, unifiedPrefix) {
			next.ServeHTTP(w, r)
			return
		}
		rc := http.NewResponseController(w)
		if err := rc.SetWriteDeadline(time.Time{}); err != nil {
			if errors.Is(err, http.ErrNotSupported) {
				warnNoSendLimit.Do(func() {
					log.Warn().Msg("The host's response writer can't set a write deadline: a client that stops reading an LLM answer is not cut off. A writer that wraps the server's needs an Unwrap method")
				})
			} else {
				warnDeadlineFailed.Do(func() {
					log.Warn().Err(err).Msg("Setting the write deadline of an LLM answer failed: the server's own write timeout applies to it. Logged once")
				})
			}
			next.ServeHTTP(w, r)
			return
		}
		limit := p.config.serverWriteTimeout()
		s := &sendLimiter{ResponseWriter: w, rc: rc, limit: limit, left: limit}
		next.ServeHTTP(s, r)
		if !s.taken {
			// The server sends what it still buffers once the handler is done,
			// and then clears the deadline: the connection's next request,
			// on any route, does not inherit it.
			_ = rc.SetWriteDeadline(time.Now().Add(s.left))
		}
	})
}

var warnNoSendLimit, warnDeadlineFailed sync.Once

type sendLimiter struct {
	http.ResponseWriter
	rc    *http.ResponseController
	limit time.Duration
	left  time.Duration // of limit, up to the next flush
	taken bool          // the handler sets its own deadlines (abortStream)
}

func (s *sendLimiter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *sendLimiter) SetWriteDeadline(t time.Time) error {
	s.taken = true
	return s.rc.SetWriteDeadline(t)
}

// send does nothing if it can't set the deadline: without one, a client that
// stops reading would hold it up for good.
func (s *sendLimiter) send(what func() error) error {
	if s.taken {
		return what()
	}
	start := time.Now()
	if err := s.rc.SetWriteDeadline(start.Add(s.left)); err != nil {
		return err
	}
	err := what()
	s.left -= time.Since(start)
	if err == nil {
		// HTTP/2 resets the stream at the deadline, also between two writes.
		err = s.rc.SetWriteDeadline(time.Time{})
	}
	return err
}

func (s *sendLimiter) Write(b []byte) (n int, err error) {
	err = s.send(func() (err error) {
		n, err = s.ResponseWriter.Write(b)
		return err
	})
	return n, err
}

func (s *sendLimiter) Flush() { _ = s.FlushError() }

func (s *sendLimiter) FlushError() error {
	err := s.send(s.rc.Flush)
	if err == nil {
		s.left = s.limit
	}
	return err
}
