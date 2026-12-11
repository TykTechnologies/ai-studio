package logger

import (
	"bytes"
	"io"
	"sync"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// Before Init or Use, Current falls back to zerolog's global logger, so what
// logs through it is never discarded by Log's zero value; after Use it is
// the host's logger.
func TestCurrentFollowsUse(t *testing.T) {
	if configured.Load() {
		t.Skip("the logger was configured before this test")
	}
	if Current() != &log.Logger {
		t.Fatal("Current() before Init/Use is not zerolog's global logger")
	}

	restoreLogger(t)
	var buf bytes.Buffer
	Use(zerolog.New(&buf))
	if Current() == &log.Logger {
		t.Fatal("Current() after Use is zerolog's global logger, not Log")
	}
	Current().Error().Msg("seen by the host")
	if !bytes.Contains(buf.Bytes(), []byte("seen by the host")) {
		t.Fatalf("the host's logger did not get the line: %q", buf.String())
	}
}

// restoreLogger puts back Log's logger, level and configured state when t
// ends.
func restoreLogger(t *testing.T) {
	t.Helper()
	prev, prevLevel, prevConfigured := current.Load(), currentLevel.Load(), configured.Load()
	t.Cleanup(func() {
		current.Store(prev)
		currentLevel.Store(prevLevel)
		configured.Store(prevConfigured)
	})
}

// Use may swap the logger while other goroutines log through Log, as a host
// or a test does while background work runs (midsommar-clean-4gzv). Run
// with -race.
func TestUseWhileLogging(t *testing.T) {
	restoreLogger(t)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					Log.Warn().Msg("background")
					_ = IsDebugEnabled()
					_ = Current()
				}
			}
		}()
	}
	for i := 0; i < 200; i++ {
		Use(zerolog.New(io.Discard).Level(zerolog.Level(i % 3)))
		SetLevel("debug")
	}
	close(stop)
	wg.Wait()
}
