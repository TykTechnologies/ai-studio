package proxy

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// callClock notes when one call's steps really happened, for tests that check
// the times the gateway records. A gateway time lies between two of these
// steps however busy the machine is; a fixed tolerance does not hold then.
type callClock struct {
	mu             sync.Mutex
	sent, done     time.Time   // around the client's call
	received       time.Time   // the vendor has the request
	vendorsWriting []time.Time // the vendor is about to write part i
}

// vendor notes when h gets a request and each of its writes.
func (c *callClock) vendor(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.received, c.vendorsWriting = time.Now(), nil
		c.mu.Unlock()
		h(clockedWriter{w, c}, r)
	}
}

type clockedWriter struct {
	http.ResponseWriter
	c *callClock
}

func (w clockedWriter) Write(b []byte) (int, error) {
	w.c.mu.Lock()
	w.c.vendorsWriting = append(w.c.vendorsWriting, time.Now())
	w.c.mu.Unlock()
	return w.ResponseWriter.Write(b)
}

func (w clockedWriter) Flush() { w.ResponseWriter.(http.Flusher).Flush() }

// call times the client's call.
func (c *callClock) call(post func() (*http.Response, []byte)) (*http.Response, []byte) {
	c.mu.Lock()
	c.sent = time.Now()
	c.mu.Unlock()
	resp, body := post()
	c.mu.Lock()
	c.done = time.Now()
	c.mu.Unlock()
	return resp, body
}

// beforeVendor is the most the gateway can have taken before the vendor had
// the request.
func (c *callClock) beforeVendor() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.received.Sub(c.sent)
}

// whole is the client's call.
func (c *callClock) whole() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.done.Sub(c.sent)
}

// vendorTook is the time from the request at the vendor to its write i (-1:
// the last): the least any time can be that starts before the request is sent
// and ends once that write is read.
func (c *callClock) vendorTook(t *testing.T, i int) time.Duration {
	return c.write(t, i).Sub(c.received)
}

// since is the time from the vendor's write i to the client's end: the most
// any time can be that starts once that write is read.
func (c *callClock) since(t *testing.T, i int) time.Duration {
	at := c.write(t, i)
	return c.done.Sub(at)
}

func (c *callClock) write(t *testing.T, i int) time.Time {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if i < 0 {
		i += len(c.vendorsWriting)
	}
	require.Less(t, i, len(c.vendorsWriting), "the vendor's writes")
	return c.vendorsWriting[i]
}

// assertBetween: got, which the gateway may have cut to whole milliseconds,
// lies between least and most.
func assertBetween(t *testing.T, least, got, most time.Duration, what string) {
	t.Helper()
	assert.GreaterOrEqual(t, got, least.Truncate(time.Millisecond), what)
	assert.LessOrEqual(t, got, most, what)
}

// awaitStep makes a vendor wait for a step of the gateway, so that what
// follows cannot come before it. The limit only ends a test that hangs.
func awaitStep(t *testing.T, what string, reached func() bool) {
	for limit := time.Now().Add(time.Minute); !reached(); time.Sleep(time.Millisecond) {
		if time.Now().After(limit) {
			t.Errorf("the gateway did not get to: %s", what)
			return
		}
	}
}
