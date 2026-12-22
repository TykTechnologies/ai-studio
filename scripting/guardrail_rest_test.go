package scripting

import (
	"errors"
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
	checked := map[uint]int{}
	run := func(delta, buffer string, final, restOnly bool) (*ScriptOutput, int) {
		t.Helper()
		before := len(p.seen())
		out, err := NewFilterRunner(f).RunScript(&ScriptInput{IsResponse: true, IsChunk: true, IsFinal: final, RestOnly: restOnly,
			RawInput: delta, CurrentBuffer: buffer, Checked: checked}, nil)
		require.NoError(t, err)
		return out, len(p.seen()) - before
	}

	_, n := run("0123", "0123", false, false) // below the cadence
	assert.Zero(t, n)
	assert.Zero(t, checked[7])
	_, n = run("45678901", "012345678901", false, false)
	assert.Equal(t, 1, n)
	assert.Equal(t, 12, checked[7])

	for _, sent := range []string{"0123", "012345678901", "012345678901 \n"} {
		_, n = run("", sent, true, true)
		assert.Zero(t, n, "nothing new in %q", sent)
	}
	out, n := run("", "012345678901 SECRET", true, true)
	assert.Equal(t, 1, n)
	require.Len(t, out.ComplianceEvents, 1)
	assert.NotContains(t, out.ComplianceEvents[0].Description, restNote)

	p.err = errors.New("down")
	checked[7] = 12
	out, _ = run("0123456789", "0123456789010123456789", false, false)
	require.True(t, checkFailed(out))
	assert.NotContains(t, out.ComplianceEvents[0].Description, restNote, "a later check may still do it")
	assert.Equal(t, 12, checked[7])
	out, n = run("", "0123456789010123456789", true, true)
	assert.Equal(t, 1, n)
	require.True(t, checkFailed(out))
	assert.Contains(t, out.ComplianceEvents[0].Description, restNote)
	assert.Equal(t, true, out.ComplianceEvents[0].Metadata["rest_not_checked"])
	_, n = run("", "0123456789010123456789", true, true)
	assert.Zero(t, n, "the last check is not tried again")
	// Nothing was sent since: the end of a whole answer reads it again, and
	// its failure leaves nothing unchecked.
	checked[7] = 22
	out, _ = run("", "0123456789010123456789", true, false)
	require.True(t, checkFailed(out))
	assert.NotContains(t, out.ComplianceEvents[0].Description, restNote)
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
			checked := map[uint]int{}
			_, err := NewFilterRunner(f).RunScript(&ScriptInput{IsResponse: true, IsChunk: true, IsFinal: true, RestOnly: true,
				CurrentBuffer: "some text", Checked: checked, RecordEvents: sink.record}, nil)
			require.NoError(t, err)
			events := sink.wait(t, 1, 5*time.Second)
			assert.True(t, strings.HasSuffix(events[0].Description, restNote), events[0].Description)
			assert.Equal(t, 9, checked[7])
		})
	}
}
