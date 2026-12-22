package partition

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Nothing runs on after Stop, whichever of Start and Stop comes first.
func TestStopBeforeStart(t *testing.T) {
	m := &Maintainer{leader: &fakeLeader{}}
	m.Stop()
	m.Start()
	assert.Nil(t, m.done, "the loop was started after Stop")
	m.Stop()
}

func TestStopWhileStarting(t *testing.T) {
	for range 200 {
		m := &Maintainer{leader: &fakeLeader{}}
		var wg sync.WaitGroup
		wg.Go(m.Start)
		wg.Go(m.Stop)
		wg.Wait()
		if m.done == nil {
			continue // Stop came first
		}
		select {
		case <-m.done:
		case <-time.After(5 * time.Second):
			t.Fatal("the loop runs on after Stop")
		}
	}
}
