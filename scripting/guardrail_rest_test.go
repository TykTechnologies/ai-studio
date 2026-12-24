package scripting

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
)

const restNote = "the rest of the answer was not checked"

// A guardrail keeps how far it has checked a stream, and the last check of one
// cut short is only of text it had not checked. A check that failed does not
// count, and the last one says what it leaves unchecked.
func TestGuardrailRest(t *testing.T) {
	p := slowFake(0)
	cfg := installFake(t, "fake_rest", p, guardrails.ActionLog)
	cfg["stream"], cfg["fail_mode"] = map[string]any{"evaluate_every_chars": 10}, "open"
	f := withID(guardrailFilter("rest", true, cfg), 7)
	checked := &StreamChecks{}
	run := func(delta, buffer string, final, restOnly bool) (*ScriptOutput, int) {
		t.Helper()
		before := len(p.seen())
		out, err := NewFilterRunner(f).RunScript(&ScriptInput{IsResponse: true, IsChunk: true, IsFinal: final, RestOnly: restOnly,
			RawInput: delta, CurrentBuffer: buffer, Checked: checked}, nil)
		require.NoError(t, err)
		return out, len(p.seen()) - before
	}
	const start, more, secret, later = "0123", "45678901", " SECRET", "0123456789"

	_, n := run(start, start, false, false) // below the cadence
	assert.Zero(t, n)
	_, n = run(more, start+more, false, false)
	assert.Equal(t, 1, n)

	for _, sent := range []string{start, start + more, start + more + " \n"} {
		_, n = run("", sent, true, true)
		assert.Zero(t, n, "nothing new in %q", sent)
	}
	out, n := run("", start+more+secret, true, true)
	assert.Equal(t, 1, n)
	require.Len(t, out.ComplianceEvents, 1)
	assert.NotContains(t, out.ComplianceEvents[0].Description, restNote)

	p.err = errors.New("down")
	checked = &StreamChecks{}
	checked.Done(7, start+more)
	out, _ = run(later, start+more+later, false, false)
	require.True(t, checkFailed(out))
	assert.NotContains(t, out.ComplianceEvents[0].Description, restNote, "a later check may still do it")
	out, n = run("", start+more+later, true, true)
	assert.Equal(t, 1, n)
	require.True(t, checkFailed(out))
	assert.Contains(t, out.ComplianceEvents[0].Description, restNote)
	assert.Equal(t, true, out.ComplianceEvents[0].Metadata["rest_not_checked"])
	_, n = run("", start+more+later, true, true)
	assert.Zero(t, n, "the last check is not tried again")
	// Nothing was sent since: the end of a whole answer reads it again, and
	// its failure leaves nothing unchecked.
	checked.Done(7, start+more+later)
	out, _ = run("", start+more+later, true, false)
	require.True(t, checkFailed(out))
	assert.NotContains(t, out.ComplianceEvents[0].Description, restNote)
}

// A guardrail that cannot even be prepared, or panics then, fails the last
// check once: it is not tried again.
func TestGuardrailRest_NotPrepared(t *testing.T) {
	for name, factory := range map[string]guardrails.Factory{
		"fails":  func(guardrails.Config) (guardrails.Provider, error) { return nil, errors.New("no such thing") },
		"panics": func(guardrails.Config) (guardrails.Provider, error) { panic("no such thing") },
	} {
		for _, shadow := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, shadow %v", name, shadow), func(t *testing.T) {
				freshShadowPool(t, 1, 1<<20)
				id := fmt.Sprintf("fake_unprepared_%d", shadowSeq.Add(1))
				cfg := installFake(t, id, slowFake(0), guardrails.ActionLog)
				guardrails.RegisterFactory(id, factory)
				cfg["shadow"] = shadow
				f := withID(guardrailFilter("rest", true, cfg), 7)
				sink := newEventSink()
				checked := &StreamChecks{}
				var events []ComplianceEventOutput
				for range 2 {
					out, err := NewFilterRunner(f).RunScript(&ScriptInput{IsResponse: true, IsChunk: true, IsFinal: true, RestOnly: true,
						CurrentBuffer: "some text", Checked: checked, RecordEvents: sink.record}, nil)
					require.NoError(t, err)
					events = append(events, out.ComplianceEvents...)
				}
				sink.mu.Lock()
				events = append(events, sink.events...)
				sink.mu.Unlock()
				require.Len(t, events, 1)
				assert.True(t, strings.HasSuffix(events[0].Description, restNote), events[0].Description)
			})
		}
	}
}

// A shadow guardrail's events, which come later, say the same.
func TestGuardrailRest_Shadow(t *testing.T) {
	for name, bytes := range map[string]int64{"fails": 1 << 20, "dropped": 1} {
		t.Run(name, func(t *testing.T) {
			freshShadowPool(t, 1, bytes)
			p := slowFake(0)
			p.err = errors.New("down")
			f := withID(shadowFilter(t, p, map[string]any{"shadow": true}), 7)
			f.ResponseFilter = true
			sink := newEventSink()
			const text = "some text"
			checked := &StreamChecks{}
			_, err := NewFilterRunner(f).RunScript(&ScriptInput{IsResponse: true, IsChunk: true, IsFinal: true, RestOnly: true,
				CurrentBuffer: text, Checked: checked, RecordEvents: sink.record}, nil)
			require.NoError(t, err)
			events := sink.wait(t, 1, 5*time.Second)
			assert.True(t, strings.HasSuffix(events[0].Description, restNote), events[0].Description)
			assert.False(t, checked.Rest(7, text), "it is not tried again")
		})
	}
}

// A shadow guardrail's check fails on its own time. Before the stream is cut
// short, the last check makes up for it; after, the failure says what it
// leaves unchecked.
func TestGuardrailRest_ShadowFailsMidStream(t *testing.T) {
	const text = "some text"
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("fails after the last check %v", late), func(t *testing.T) {
			freshShadowPool(t, 1, 1<<20)
			release := make(chan struct{})
			p := &fakeProvider{err: errors.New("down"), verdict: func(guardrails.Input) guardrails.Verdict { return guardrails.Verdict{} }}
			f := withID(shadowFilter(t, p, map[string]any{"shadow": true, "stream": map[string]any{"evaluate_every_chars": 1}}), 7)
			f.ResponseFilter = true
			provider := f.Config["provider"].(string)
			guardrails.RegisterFactory(provider, func(guardrails.Config) (guardrails.Provider, error) { return gatedProvider{p, release}, nil })
			sink := newEventSink()
			checked := &StreamChecks{}
			run := func(final bool) {
				_, err := NewFilterRunner(f).RunScript(&ScriptInput{IsResponse: true, IsChunk: true, IsFinal: final, RestOnly: final,
					RawInput: text, CurrentBuffer: text, Checked: checked, RecordEvents: sink.record}, nil)
				require.NoError(t, err)
			}
			run(false)
			if late {
				run(true) // the check that runs covers the text
				close(release)
				events := sink.wait(t, 1, 5*time.Second)
				assert.True(t, strings.HasSuffix(events[0].Description, restNote), events[0].Description)
				assert.Len(t, p.seen(), 1)
				return
			}
			close(release)
			events := sink.wait(t, 1, 5*time.Second)
			assert.NotContains(t, events[0].Description, restNote)
			run(true)
			events = sink.wait(t, 1, 5*time.Second)
			assert.True(t, strings.HasSuffix(events[len(events)-1].Description, restNote), events[len(events)-1].Description)
			assert.Len(t, p.seen(), 2)
		})
	}
}

// gatedProvider answers once release is closed.
type gatedProvider struct {
	*fakeProvider
	release chan struct{}
}

func (g gatedProvider) Classify(ctx context.Context, in guardrails.Input) (guardrails.Verdict, error) {
	<-g.release
	return g.fakeProvider.Classify(ctx, in)
}
