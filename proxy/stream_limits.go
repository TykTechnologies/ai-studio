package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	// DefaultStreamIdleTimeout and DefaultStreamMaxDuration are the stream
	// limits where the configuration sets none.
	DefaultStreamIdleTimeout = 5 * time.Minute
	DefaultStreamMaxDuration = 30 * time.Minute
)

func (c *Config) streamIdleTimeout() time.Duration {
	if c != nil && c.StreamIdleTimeout > 0 {
		return c.StreamIdleTimeout
	}
	return DefaultStreamIdleTimeout
}

func (c *Config) streamMaxDuration() time.Duration {
	if c != nil && c.StreamMaxDuration > 0 {
		return c.StreamMaxDuration
	}
	return DefaultStreamMaxDuration
}

// streamLimitError is the limit that ended a stream.
type streamLimitError struct {
	end   streamEnd
	limit time.Duration
}

func (e *streamLimitError) Error() string {
	switch e.end {
	case streamIdled:
		return fmt.Sprintf("the vendor sent nothing for %s (stream idle limit)", e.limit)
	case streamTooLong:
		return fmt.Sprintf("the stream did not end within %s (stream duration limit)", e.limit)
	}
	return fmt.Sprintf("the vendor did not answer within %s", e.limit)
}

// Timeout makes it a timeout for upstreamTransportStatus.
func (e *streamLimitError) Timeout() bool { return true }

// streamLimits ends a vendor's stream that sends nothing for too long, or does
// not end. Only the time spent waiting for the vendor counts as idle: a client
// that reads slowly, or a filter that takes a while, is not the vendor's doing.
type streamLimits struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	max    *time.Timer
	idle   *time.Timer // nil: no idle limit
	after  time.Duration
}

// limitStream starts the limits of the vendor call that answers r, waiting for
// its response included. The call is made on ctx; release ends it.
//
// A buffered call of the OpenAI-compatible endpoints streams from here too, but
// keeps the limit of every buffered call: its client sees no progress, and a
// longer LLMTimeout must hold for a vendor that thinks in silence.
func (p *Proxy) limitStream(r *http.Request) *streamLimits {
	ctx, cancel := context.WithCancelCause(r.Context())
	l := &streamLimits{ctx: ctx, cancel: cancel}
	stop := func(after time.Duration, end streamEnd, limit time.Duration) *time.Timer {
		return time.AfterFunc(after, func() { cancel(&streamLimitError{end, limit}) })
	}
	longest := p.config.streamMaxDuration()
	left := longest
	if hop, _ := r.Context().Value(hopEndKey{}).(*hopEnd); hop != nil {
		if hop.buffered {
			l.max = stop(p.config.llmTimeout(), streamTimedOut, p.config.llmTimeout())
			return l
		}
		if hop.attempt != nil { // earlier attempts count
			left = time.Until(hop.attempt.endsAt)
		}
	}
	l.after = p.config.streamIdleTimeout()
	l.max = stop(left, streamTooLong, longest)
	l.idle = stop(l.after, streamIdled, l.after)
	return l
}

// release stops the limits and closes the vendor's connection, if it is open.
func (l *streamLimits) release() {
	l.max.Stop()
	l.pause()
	l.cancel(nil)
}

func (l *streamLimits) pause() {
	if l.idle != nil {
		l.idle.Stop()
	}
}

// failure is err, or the limit that caused it.
func (l *streamLimits) failure(err error) error {
	var limit *streamLimitError
	if err != nil && !errors.Is(err, io.EOF) && errors.As(context.Cause(l.ctx), &limit) {
		return limit
	}
	return err
}

// answered is called once the call has its response or failed: from then on
// reading the body is what waits for the vendor.
func (l *streamLimits) answered(resp *http.Response, err error) (*http.Response, error) {
	l.pause()
	if err != nil {
		return resp, l.failure(err)
	}
	resp.Body = &limitedBody{resp.Body, l}
	return resp, nil
}

type limitedBody struct {
	io.ReadCloser
	limits *streamLimits
}

func (b *limitedBody) Read(p []byte) (int, error) {
	l := b.limits
	if l.idle != nil {
		l.idle.Reset(l.after)
	}
	n, err := b.ReadCloser.Read(p)
	l.pause()
	return n, l.failure(err)
}
