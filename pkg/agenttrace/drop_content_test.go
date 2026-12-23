package agenttrace

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type oneEventSink struct{ got []*Event }

func (s *oneEventSink) Enqueue(ev *Event) bool { s.got = append(s.got, ev); return true }

// Content added before or after DropContent, and what was read out of it,
// does not reach the Sink.
func TestRecorder_DropContent(t *testing.T) {
	wasEnabled := Enabled()
	SetEnabled(true)
	sink := &oneEventSink{}
	SetSink(sink)
	t.Cleanup(func() { SetSink(nil); SetEnabled(wasEnabled) })

	_, rec := Begin(t.Context())
	require.NotNil(t, rec)
	add := func() {
		rec.CaptureRaw(PartRequest, "application/json", []byte("the prompt"))
		rec.AddPart(PayloadPart{Part: PartRequest})
		rec.Update(func(ev *Event) { ev.Extracts.OfferedTools = []string{"search"} })
	}
	add()
	rec.DropContent()
	add()
	rec.Update(func(ev *Event) { ev.Kind = KindLLMInference })
	rec.Finish()

	require.Len(t, sink.got, 1)
	assert.Empty(t, sink.got[0].Raw)
	assert.Empty(t, sink.got[0].Parts)
	assert.Equal(t, Extracts{}, sink.got[0].Extracts)
	(*Recorder)(nil).DropContent()
}
