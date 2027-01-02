package analytics

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const panicCanary = "panic-content-canary"

// panickingProcessor panics halfway through an event of App 13.
type panickingProcessor struct{}

func (panickingProcessor) Process(ev *agenttrace.Event) {
	if ev.Identity.AppID == 13 {
		ev.Parts = append(ev.Parts, agenttrace.PayloadPart{Part: agenttrace.PartResponse, ContentState: agenttrace.StateFull, Data: []byte(panicCanary)})
		panic("cannot process " + panicCanary)
	}
}

// plainSealer seals nothing, so a test sees what would be sealed. It panics for
// an event whose content says so.
type plainSealer struct{}

func (plainSealer) Seal(plain, _ []byte) ([]byte, error) {
	if bytes.Contains(plain, []byte("seal-panic")) {
		panic("cannot seal " + panicCanary)
	}
	return plain, nil
}
func (plainSealer) Open(sealed, _ []byte) ([]byte, error) { return sealed, nil }

// lockedBuffer is a log destination the worker writes while the test reads.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLog collects what is logged at any level until the test ends.
func captureLog(t *testing.T) *lockedBuffer {
	t.Helper()
	prev, level := logger.Log.Logger(), zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.TraceLevel)
	logs := &lockedBuffer{}
	logger.Use(zerolog.New(logs))
	t.Cleanup(func() { logger.Use(prev); zerolog.SetGlobalLevel(level) })
	return logs
}

// An event whose processing panics is staged without its content, one that
// can't be encoded is dropped, and the others of the batch are staged.
func TestCapturePanicKeepsTheOtherEvents(t *testing.T) {
	agenttrace.SetContentProcessor(panickingProcessor{})
	agenttrace.SetSealer(plainSealer{})
	t.Cleanup(func() { agenttrace.SetContentProcessor(nil); agenttrace.SetSealer(nil) })

	captureDBs(t, func(t *testing.T, db *gorm.DB) {
		logs := captureLog(t)
		h := NewDatabaseHandler(context.Background(), db)
		t.Cleanup(h.Stop)

		bad := captureEvent(13, panicCanary)
		bad.Raw = []agenttrace.RawPart{{Part: agenttrace.PartResponse, Data: []byte(panicCanary), Bytes: 99}}
		bad.ErrorMessage = panicCanary
		bad.GatewayEvents[0].Detail = panicCanary
		h.RecordCaptureEvents(context.Background(), []*agenttrace.Event{captureEvent(1, "first"), bad, captureEvent(2, "seal-panic"), captureEvent(3, "last")})
		require.Eventually(t, func() bool { return h.capture != nil && h.capture.Depth() == 0 }, 5*time.Second, 20*time.Millisecond)

		rows := stagedRows(t, db)
		require.Len(t, rows, 3)
		assert.Equal(t, []uint{1, 13, 3}, []uint{rows[0].AppID, rows[1].AppID, rows[2].AppID})
		assert.NotContains(t, string(rows[1].Event), panicCanary)
		ev, err := agenttrace.DecodeStaged(rows[1].Event, rows[1].IdempotencyKey)
		require.NoError(t, err)
		require.Len(t, ev.Parts, 2)
		for _, part := range ev.Parts {
			assert.Equal(t, agenttrace.StateDropped, part.ContentState)
		}
		assert.Equal(t, uint64(1), h.capture.Dropped(agenttrace.DropPayload))
		assert.Equal(t, uint64(1), h.capture.Dropped(agenttrace.DropWriteError))

		// The worker goes on with the next batch.
		h.RecordCaptureEvents(context.Background(), []*agenttrace.Event{captureEvent(4, "next")})
		require.Eventually(t, func() bool { return len(stagedRows(t, db)) == 4 }, 5*time.Second, 20*time.Millisecond)

		assert.Contains(t, logs.String(), bad.SpanID.String())
		assert.Contains(t, logs.String(), "panickingProcessor")
		assert.NotContains(t, logs.String(), panicCanary)
	})
}
