package compress

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/promptcompress/config"
)

// A rewrite that failed its post-check is an error, so a projection counts
// the turn as failed instead of as compressed; every other outcome is a body.
func TestRewritten(t *testing.T) {
	body := []byte(`{}`)
	if out, err := rewritten(body, Report{Outcome: OutcomeRejected, Reason: ReasonPostCheck}); err == nil || out != nil {
		t.Errorf("rejected: got %q, %v", out, err)
	}
	for _, o := range []Outcome{OutcomeCompressed, OutcomeUnchanged, OutcomeSkipped} {
		if out, err := rewritten(body, Report{Outcome: o}); err != nil || string(out) != string(body) {
			t.Errorf("%s: got %q, %v", o, out, err)
		}
	}
}

// The external engine is never run. A policy that names one gives the same
// body and counts as without it, and the report says what is missing.
func TestEngineNotRun(t *testing.T) {
	parse := func(engine string) *config.Policy {
		cfg, err := config.ParseJSON([]byte(`{"engine_main_url": "http://127.0.0.1:1", "policies": {"p": {"level": 2, "min_unit_tokens": 0` + engine + `}}}`))
		require.NoError(t, err)
		p, ok := cfg.Policy("p")
		require.True(t, ok)
		return p
	}
	body := agentBody(4, 8192)
	without, rep := New(Options{}).Compress(Input{Format: "openai", Body: body, Policy: parse("")})
	require.Equal(t, OutcomeCompressed, rep.Outcome)
	assert.Empty(t, rep.EngineNotRun)

	with, got := New(Options{}).Compress(Input{Format: "openai", Body: body, Policy: parse(`, "engine": {"name": "main", "kind": "headroom"}`)})
	assert.Equal(t, "headroom", got.EngineNotRun)
	assert.NotEqual(t, rep.PolicyHash, got.PolicyHash)
	assert.Equal(t, string(without), string(with))
	got.EngineNotRun, got.PolicyHash = "", rep.PolicyHash
	assert.Equal(t, rep, got)
}
