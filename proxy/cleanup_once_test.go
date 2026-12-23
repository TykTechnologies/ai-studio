package proxy

import (
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keptTest keeps the cleanup functions it is given, as the testing package
// does for a finished parallel test.
type keptTest struct {
	testing.TB
	cleanups []func()
}

func (k *keptTest) Cleanup(fn func()) { k.cleanups = append(k.cleanups, fn) }

// What a cleanup function holds is released once it has run, although the
// testing package still keeps the function.
func TestCleanupOnce_ReleasesWhatItHeld(t *testing.T) {
	kept := &keptTest{TB: t}
	released := make(chan struct{})
	ran := 0
	func() {
		harness := &struct{ db [1024]byte }{}
		runtime.AddCleanup(harness, func(c chan struct{}) { close(c) }, released)
		cleanupOnce(kept, func() {
			ran++
			runtime.KeepAlive(harness)
		})
	}()
	require.Len(t, kept.cleanups, 1)
	kept.cleanups[0]()
	assert.Equal(t, 1, ran)

	require.Eventually(t, func() bool {
		runtime.GC()
		select {
		case <-released:
			return true
		default:
			return false
		}
	}, 10*time.Second, 10*time.Millisecond, "the finished cleanup still holds the harness")
	runtime.KeepAlive(kept)
}
