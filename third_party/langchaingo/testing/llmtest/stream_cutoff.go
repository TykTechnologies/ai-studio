package llmtest

// Tyk: not in upstream.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// CutOffStream describes a driver's streaming call to StreamCutOffs.
type CutOffStream struct {
	// ContentType of the vendor's answer.
	ContentType string
	// Partial is the start of an answer: at least one text chunk, and no end
	// marker.
	Partial string
	// Call streams one answer from the vendor at url through the driver.
	Call func(ctx context.Context, url string, fn func(context.Context, []byte) error) error
}

// ExpiringContext is a context whose deadline passes when Expire is called,
// so that a test hits the deadline at a known point of the stream.
type ExpiringContext struct {
	context.Context
	once sync.Once
	done chan struct{}
}

// NewExpiringContext returns a context that has not expired yet.
func NewExpiringContext() *ExpiringContext {
	return &ExpiringContext{Context: context.Background(), done: make(chan struct{})}
}

// Expire makes the deadline pass.
func (c *ExpiringContext) Expire() { c.once.Do(func() { close(c.done) }) }

// Done implements context.Context.
func (c *ExpiringContext) Done() <-chan struct{} { return c.done }

// Err implements context.Context.
func (c *ExpiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// StreamCutOffs checks that a driver returns an error for a stream that stops
// before the vendor's end marker, and frees the connection when it is the one
// to stop.
func StreamCutOffs(t *testing.T, s CutOffStream) {
	t.Helper()
	errCaller := errors.New("stopped by the caller")

	for _, tc := range []struct {
		name string
		// end is what the vendor does after the partial answer.
		end func(r *http.Request)
		// onChunk is what the caller does with each chunk.
		onChunk func(ctx *ExpiringContext) error
		wantErr error
		// clientStops: the driver ends the call, and must close the connection.
		clientStops bool
	}{
		{
			name:        "deadline",
			end:         func(r *http.Request) { <-r.Context().Done() },
			onChunk:     func(ctx *ExpiringContext) error { ctx.Expire(); return nil },
			wantErr:     context.DeadlineExceeded,
			clientStops: true,
		},
		{
			name:    "connection broken",
			end:     func(*http.Request) { panic(http.ErrAbortHandler) },
			wantErr: io.ErrUnexpectedEOF,
		},
		{
			name:    "clean close before the end marker",
			end:     func(*http.Request) {},
			wantErr: io.ErrUnexpectedEOF,
		},
		{
			name:        "caller stops the stream",
			end:         func(r *http.Request) { <-r.Context().Done() },
			onChunk:     func(*ExpiringContext) error { return errCaller },
			wantErr:     errCaller,
			clientStops: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			released := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(released)
				// The server only notices a closed connection once the
				// request body has been read.
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", s.ContentType)
				_, _ = io.WriteString(w, s.Partial)
				_ = http.NewResponseController(w).Flush()
				tc.end(r)
			}))
			defer srv.Close()
			defer srv.CloseClientConnections()

			ctx := NewExpiringContext()
			defer ctx.Expire()
			chunks := 0
			err := s.Call(ctx, srv.URL, func(context.Context, []byte) error {
				chunks++
				if tc.onChunk != nil {
					return tc.onChunk(ctx)
				}
				return nil
			})
			if err == nil {
				t.Fatal("a cut-off stream was returned as a complete answer")
			}
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("error = %v, want one that matches %v", err, tc.wantErr)
			}
			if chunks == 0 {
				t.Error("the stream was cut off before its first chunk")
			}
			if tc.clientStops {
				select {
				case <-released:
				case <-time.After(10 * time.Second):
					t.Error("the driver left the connection open")
				}
			}
		})
	}
}
