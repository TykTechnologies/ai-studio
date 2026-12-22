package compress

import (
	"fmt"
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

// A rewrite follows the config it is made for: max_body_bytes, smaller and
// larger than the default.
func TestRewriteMaxBodyBytes(t *testing.T) {
	small := agentBody(4, 8192)
	large := agentBody(4, config.DefaultMaxBodyBytes+(1<<20))
	require.Greater(t, len(large), config.DefaultMaxBodyBytes)
	for _, tc := range []struct {
		name       string
		body       []byte
		limit      string
		compressed bool
	}{
		{"default", small, "", true},
		{"over a small limit", small, `"max_body_bytes": 1024,`, false},
		{"over the default", large, "", false},
		{"under a large limit", large, `"max_body_bytes": 8388608,`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.ParseJSON([]byte(`{` + tc.limit + `"policies": {"p": {"level": 1, "min_unit_tokens": 0, "protect_recent_turns": 0}}}`))
			require.NoError(t, err)
			p, ok := cfg.Policy("p")
			require.True(t, ok)
			out, err := New(Options{}).Rewrite("openai", cfg, p, false)(tc.body)
			require.NoError(t, err)
			assert.Equal(t, tc.compressed, len(out) < len(tc.body))
		})
	}
}

// Level 3 is lowered to 2 only for an LLM with request filters under a
// config that does not allow lossy levels there.
func TestRewriteCapsLossyLevels(t *testing.T) {
	body := agentBody(4, 65536)
	at := func(level int, allow, filters bool) string {
		cfg, err := config.ParseJSON(fmt.Appendf(nil, `{"lossy_with_request_filters": %v, "policies": {"p": {"level": %d, "min_unit_tokens": 0, "protect_recent_turns": 0, "max_unit_tokens": 500}}}`, allow, level))
		require.NoError(t, err)
		p, ok := cfg.Policy("p")
		require.True(t, ok)
		out, err := New(Options{}).Rewrite("openai", cfg, p, filters)(body)
		require.NoError(t, err)
		return string(out)
	}
	level2, level3 := at(2, false, false), at(3, false, false)
	require.NotEqual(t, level2, level3)
	assert.Equal(t, level2, at(3, false, true), "capped")
	assert.Equal(t, level3, at(3, true, true), "allowed by the config")
	assert.Equal(t, level3, at(3, true, false), "no request filters")
}
