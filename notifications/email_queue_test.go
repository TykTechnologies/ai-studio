package notifications

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// With a server that hangs and more emails waiting, no send starts after Stop.
// Repeated: a select with both the stop and an email ready picks at random.
func TestEmailQueueSendsNothingAfterStop(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	for range 50 {
		var started atomic.Int32
		first := make(chan struct{})
		q := NewEmailQueue(8, time.Minute)
		for range 6 {
			q.Add("id", 1, func() error {
				if started.Add(1) == 1 {
					close(first)
				}
				<-release
				return nil
			})
		}
		<-first
		q.Stop()
		time.Sleep(5 * time.Millisecond)
		assert.EqualValues(t, 1, started.Load())
	}
}
