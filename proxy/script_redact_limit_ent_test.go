//go:build enterprise

package proxy

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
	"github.com/TykTechnologies/midsommar/v2/scripting"
)

// The redaction helpers of enterprise and maxPathBytes have the same limit: a
// body just under it can be redacted, and one just over it can't.
func TestMaxPathBytes_SameInTheRedactionHelpers(t *testing.T) {
	body := `{"messages":[{"role":"user","content":"a"}],"` + strings.Repeat("x", 100_000) + `":[` + list(350, "1") + `]}`
	doc, err := segments.Parse(segments.FormatOpenAI, []byte(body))
	require.NoError(t, err)
	over := doc.PathBytes() - maxPathBytes([]byte(body))
	require.Positive(t, over)

	// Each space raises the limit by eight.
	spaces := (over + 7) / 8
	for n, passes := range map[int]bool{spaces: true, spaces - 1: false} {
		raw := body + strings.Repeat(" ", n)
		require.Equal(t, passes, doc.PathBytes() <= maxPathBytes([]byte(raw)))
		out, err := scripting.NewScriptRunner([]byte(`output := {block: false, payload: import("tyk").redact_pattern(input, "SECRET", "x"), message: ""}`)).
			RunScript(&scripting.ScriptInput{RawInput: raw, Format: segments.FormatOpenAI}, nil)
		if passes {
			require.NoError(t, err)
			assert.True(t, out.Payload == raw, "the body changed")
		} else {
			assert.ErrorContains(t, err, "names of its fields are too long")
		}
	}
}
