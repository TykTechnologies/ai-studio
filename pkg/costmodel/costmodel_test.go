package costmodel

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// byteEstimate is the plugin's tokenizer-free estimate.
type byteEstimate struct{}

func (byteEstimate) Name() string       { return "bytes/4" }
func (byteEstimate) Count(s string) int { return (len(s) + 3) / 4 }

// goldenSession is one session of testdata/plugin_golden.json: what the
// plugin's own code gives for it.
type goldenSession struct {
	Name    string `json:"name"`
	Format  string `json:"format"`
	Chained bool   `json:"chained"`
	// FirstTurns limits the session to its first turns; 0 is all 30.
	FirstTurns int `json:"first_turns"`
	Price      struct {
		Vendor       string  `json:"vendor"`
		CPIT         float64 `json:"cpit"`
		CPT          float64 `json:"cpt"`
		CacheWritePT float64 `json:"cache_write_pt"`
		CacheReadPT  float64 `json:"cache_read_pt"`
	} `json:"price"`
	// Projections by "<tokenizer>/<bodies>".
	Projections map[string]Projection `json:"projections"`
	// LastTurnCounts are the tokens of the last body in the session's own
	// format, by model.
	LastTurnCounts map[string]int `json:"last_turn_counts"`
}

func (g goldenSession) price() models.ModelPrice {
	return models.ModelPrice{Vendor: g.Price.Vendor, CPIT: g.Price.CPIT, CPT: g.Price.CPT, CacheWritePT: g.Price.CacheWritePT, CacheReadPT: g.Price.CacheReadPT}
}

// session reads the recorded bodies; the plugin bills 400 output tokens a
// turn.
func (g goldenSession) session(t *testing.T) Session {
	t.Helper()
	s := Session{Format: g.Format, Chained: g.Chained}
	bodies := readBodies(t, g.Name)
	if g.FirstTurns > 0 {
		bodies = bodies[:g.FirstTurns]
	}
	for _, b := range bodies {
		s.Turns = append(s.Turns, Turn{Body: b, OutputTokens: 400})
	}
	return s
}

func goldenSessions(t *testing.T) []goldenSession {
	t.Helper()
	raw, err := os.ReadFile("testdata/plugin_golden.json")
	require.NoError(t, err)
	var gs []goldenSession
	require.NoError(t, json.Unmarshal(raw, &gs))
	require.Len(t, gs, 6)
	return gs
}

// readBodies reads a session file: gzip over one line per turn, the number
// of leading bytes shared with the previous body, a tab, and the rest.
func readBodies(t *testing.T, name string) [][]byte {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "sessions", name+".turns.gz"))
	require.NoError(t, err)
	defer f.Close()
	zr, err := gzip.NewReader(f)
	require.NoError(t, err)
	r := bufio.NewReader(zr)
	var bodies [][]byte
	var prev []byte
	for {
		line, err := r.ReadBytes('\n')
		if err == io.EOF && len(line) == 0 {
			require.Len(t, bodies, 30)
			return bodies
		}
		require.NoError(t, err)
		shared, rest, ok := bytes.Cut(line[:len(line)-1], []byte("\t"))
		require.True(t, ok)
		n, err := strconv.Atoi(string(shared))
		require.NoError(t, err)
		prev = append(append([]byte(nil), prev[:n]...), rest...)
		bodies = append(bodies, prev)
	}
}

// truncate cuts every tool result leaf to 600 bytes: the plugin's
// `truncator` test compressor.
func truncate(format string) Rewrite {
	const keep = 600
	return func(body []byte) ([]byte, error) {
		units, err := segments.ExtractUnits(format, body)
		if err != nil {
			return nil, err
		}
		var edits []segments.Edit
		for _, u := range units {
			if u.Kind != guardrails.KindToolResult {
				continue
			}
			for _, l := range u.Leaves {
				if len(l.Text) <= keep {
					continue
				}
				head := l.Text[:keep]
				for !utf8.ValidString(head) {
					head = head[:len(head)-1]
				}
				edits = append(edits, segments.Edit{Path: l.Path, Old: l.Text, New: head + " [cut]"})
			}
		}
		if len(edits) == 0 {
			return body, nil
		}
		return segments.Apply(body, edits)
	}
}

func project(t *testing.T, s Session, p models.ModelPrice, tk Tokenizer, rewrite Rewrite) Projection {
	t.Helper()
	r, err := Project(t.Context(), s, p, tk, rewrite)
	require.NoError(t, err)
	return r
}

func requireProjection(t *testing.T, want, got Projection) {
	t.Helper()
	require.InDelta(t, want.Cost, got.Cost, 1e-12)
	got.Cost = want.Cost
	require.Equal(t, want, got)
}

// The results equal the plugin's on its own session fixtures, for every
// vendor and with the bodies as recorded and rewritten.
func TestProjectMatchesPlugin(t *testing.T) {
	t.Parallel()
	for _, g := range goldenSessions(t) {
		t.Run(fmt.Sprintf("%s/%d", g.Name, g.FirstTurns), func(t *testing.T) {
			t.Parallel()
			s := g.session(t)
			requireProjection(t, g.Projections["bytes/recorded"], project(t, s, g.price(), byteEstimate{}, nil))
			requireProjection(t, g.Projections["bytes/truncated"], project(t, s, g.price(), byteEstimate{}, truncate(g.Format)))

			tk := EstimatorFor(g.Format, "")
			if testing.Short() && tk.Name() != EstimatorChars && !g.Chained && g.FirstTurns == 0 {
				t.Skip("BPE-encoding a full-history session takes a minute with -race")
			}
			requireProjection(t, g.Projections["estimator/recorded"], project(t, s, g.price(), tk, nil))
			requireProjection(t, g.Projections["estimator/truncated"], project(t, s, g.price(), tk, truncate(g.Format)))
		})
	}
}

func TestEstimatorMatchesPlugin(t *testing.T) {
	t.Parallel()
	for _, g := range goldenSessions(t) {
		bodies := readBodies(t, g.Name)
		last := string(bodies[len(bodies)-1])
		for model, want := range g.LastTurnCounts {
			assert.Equal(t, want, EstimatorFor(g.Format, model).Count(last), "%s as %s", g.Name, model)
		}
	}
}

func TestEstimatorFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ format, model, want string }{
		{"openai", "", EstimatorO200k},
		{"openai", "gpt-4o", EstimatorO200k},
		{"openai_responses", "gpt-5-codex", EstimatorO200k},
		{"openai", "gpt-3.5-turbo", EstimatorCL100k},
		{"openai", "gpt-4", EstimatorCL100k},
		{"openai", "openai/GPT-4-turbo", EstimatorCL100k},
		// Either the format or the model is enough for a vocabulary.
		{"openai", "claude-sonnet-4-5", EstimatorO200k},
		{"openai", "llama3", EstimatorO200k},
		{"anthropic", "gpt-4", EstimatorCL100k},
		{"ollama", "llama3", EstimatorChars},
		{"anthropic", "claude-sonnet-4-5", EstimatorChars},
		{"bedrock", "openai.gpt-oss-120b", EstimatorChars},
	} {
		e := EstimatorFor(tc.format, tc.model)
		assert.Equal(t, tc.want, e.Name(), "%s %s", tc.format, tc.model)
		assert.Zero(t, e.Count(""))
		n := e.Count("hello world, this is a test")
		assert.True(t, n > 0 && n <= 20, "%s: count %d", e.Name(), n)
	}
}

func TestZeroEstimatorCounts(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 2, new(Estimator).Count("12345678"))
}

// A rewrite that changes the start of every body loses the prompt cache, so
// it costs more than leaving the session alone.
func TestProjectUnstableRewriteLosesCache(t *testing.T) {
	t.Parallel()
	g := goldenSessions(t)[0]
	require.Equal(t, "anthropic_agent_30", g.Name)
	s, n := g.session(t), 0
	unstable := func(body []byte) ([]byte, error) {
		n++
		return append([]byte(`{"x":`+strconv.Itoa(n)+`,`), body[1:]...), nil
	}
	base := project(t, s, g.price(), byteEstimate{}, nil)
	got := project(t, s, g.price(), byteEstimate{}, unstable)
	assert.Positive(t, base.Usage.CacheRead)
	assert.Zero(t, got.Usage.CacheRead)
	assert.Greater(t, got.Cost, base.Cost)
}

func TestProjectFailedRewriteKeepsRecordedBody(t *testing.T) {
	t.Parallel()
	g := goldenSessions(t)[0]
	s := g.session(t)
	want := project(t, s, g.price(), byteEstimate{}, nil)
	want.FailedTurns = len(s.Turns)
	got := project(t, s, g.price(), byteEstimate{}, func([]byte) ([]byte, error) { return nil, errors.New("no") })
	assert.Equal(t, want, got)
}

func TestCost(t *testing.T) {
	t.Parallel()
	p := models.ModelPrice{Vendor: "anthropic", CPIT: 3e-6, CPT: 15e-6, CacheWritePT: 3.75e-6, CacheWrite1hPT: 6e-6, CacheReadPT: 0.3e-6}
	u := Usage{Input: 1000, Output: 200, CacheWrite: 3000, CacheWrite1h: 500, CacheRead: 50000}
	want := 3e-6*1000 + 15e-6*200 + 3.75e-6*2500 + 6e-6*500 + 0.3e-6*50000
	assert.InDelta(t, want, Cost(p, u), 1e-12)

	// OpenAI with no cache price set bills cache reads at the input price,
	// as the gateway does.
	o := models.ModelPrice{Vendor: "openai", CPIT: 2e-6, CPT: 8e-6}
	assert.InDelta(t, 2e-6*1000, Cost(o, Usage{CacheRead: 1000}), 1e-12)
}

func TestUsage(t *testing.T) {
	t.Parallel()
	u := Usage{Input: 1, Output: 2, CacheWrite: 3, CacheWrite1h: 1, CacheRead: 4}
	assert.Equal(t, Usage{Input: 2, Output: 4, CacheWrite: 6, CacheWrite1h: 2, CacheRead: 8}, u.Add(u))
	assert.Equal(t, 8, u.PromptTotal())
	assert.InDelta(t, 0.5, u.CacheReadShare(), 1e-12)
	assert.False(t, math.IsNaN(Usage{}.CacheReadShare()))
}

func TestTurnUsage(t *testing.T) {
	t.Parallel()
	anth, oai := CacheRuleFor("anthropic"), CacheRuleFor("openai")
	stepped := 1024 + (5000-1024)/128*128
	for _, c := range []struct {
		name           string
		rule           CacheRule
		tokens, shared int
		explicit       bool
		want           Usage
	}{
		{"first turn writes", anth, 5000, 0, true, Usage{CacheWrite: 5000, Output: 10}},
		{"next turn reads prefix", anth, 6000, 5000, true, Usage{CacheRead: 5000, CacheWrite: 1000, Output: 10}},
		{"no breakpoints no cache", anth, 6000, 5000, false, Usage{Input: 6000, Output: 10}},
		{"short prefix not cached", anth, 6000, 900, true, Usage{CacheWrite: 6000, Output: 10}},
		{"short request not written", anth, 900, 0, true, Usage{Input: 900, Output: 10}},
		{"openai 128 steps", oai, 6000, 5000, false, Usage{CacheRead: stepped, Input: 6000 - stepped, Output: 10}},
		{"openai short", oai, 900, 800, false, Usage{Input: 900, Output: 10}},
		{"gemini", CacheRuleFor("google_ai"), 6000, 5000, false, Usage{CacheRead: 5000, Input: 1000, Output: 10}},
		{"no rule", CacheRuleFor("ollama"), 5000, 5000, true, Usage{Input: 5000, Output: 10}},
	} {
		assert.Equal(t, c.want, TurnUsage(c.rule, c.tokens, c.shared, c.explicit, 10), c.name)
	}
}

// The vendor holds a chained session's history, so what two requests have
// in common is not a cached prefix.
func TestProjectChainedSessionSharesNothing(t *testing.T) {
	t.Parallel()
	body := bytes.Repeat([]byte("x"), 8000)
	s := Session{Format: "openai_responses", Turns: []Turn{{Body: body}, {Body: body}}}
	assert.Positive(t, project(t, s, models.ModelPrice{}, byteEstimate{}, nil).Usage.CacheRead)
	s.Chained = true
	assert.Equal(t, Usage{Input: 4000}, project(t, s, models.ModelPrice{}, byteEstimate{}, nil).Usage)
}

func TestProjectStopsBetweenTurns(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	turns := 0
	s := Session{Format: "openai", Turns: make([]Turn, 5)}
	r, err := Project(ctx, s, models.ModelPrice{}, byteEstimate{}, func(body []byte) ([]byte, error) {
		if turns++; turns == 2 {
			cancel()
		}
		return []byte("body"), nil
	})
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, r)
	assert.Equal(t, 2, turns)
}

// Only a real breakpoint turns caching on: not the same words in a prompt or
// a tool's schema.
func TestProjectCacheBreakpoints(t *testing.T) {
	t.Parallel()
	pad := strings.Repeat("x", 8000)
	for _, c := range []struct {
		name, format, body string
		cached             bool
	}{
		{"content block", "anthropic", `{"messages":[{"role":"user","content":[{"type":"text","text":"` + pad + `","cache_control":{"type":"ephemeral"}}]}]}`, true},
		{"format in capitals", "Anthropic", `{"messages":[{"role":"user","content":[{"type":"text","text":"` + pad + `","cache_control":{"type":"ephemeral"}}]}]}`, true},
		{"bedrock", "bedrock", `{"messages":[{"role":"user","content":[{"text":"` + pad + `"},{"cachePoint":{"type":"default"}}]}]}`, true},
		{"anthropic body on bedrock", "bedrock", `{"messages":[{"role":"user","content":[{"type":"text","text":"` + pad + `","cache_control":{"type":"ephemeral"}}]}]}`, true},
		{"tool schema", "anthropic", `{"tools":[{"name":"t","input_schema":{"properties":{"cache_control":{"type":"object"}}}}],"messages":[{"role":"user","content":"` + pad + `"}]}`, false},
		{"unreadable", "anthropic", `{"cache_control": ` + pad, false},
	} {
		s := Session{Format: c.format, Turns: []Turn{{Body: []byte(c.body)}, {Body: []byte(c.body)}}}
		u := project(t, s, models.ModelPrice{}, byteEstimate{}, nil).Usage
		assert.Equal(t, c.cached, u.CacheRead > 0, c.name)
		assert.Equal(t, c.cached, u.CacheWrite > 0, c.name)
	}
}

// countingTokenizer counts the calls.
type countingTokenizer struct {
	byteEstimate
	calls int
}

func (c *countingTokenizer) Count(s string) int { c.calls++; return c.byteEstimate.Count(s) }

// Counting is what takes the time, so nothing is counted twice or in vain.
func TestProjectCountsOnlyWhatItNeeds(t *testing.T) {
	t.Parallel()
	same := func(b []byte) ([]byte, error) { return b, nil }
	failing := func([]byte) ([]byte, error) { return nil, errors.New("no") }
	for _, c := range []struct {
		name, format, first, second string
		rewrite                     Rewrite
		want                        int
	}{
		{"shared prefix", "openai", "abc", "abd", same, 3},
		{"failed rewrite", "openai", "abc", "abd", failing, 3},
		{"same body", "openai", "abc", "abc", same, 2},
		{"longer body", "openai", "abc", "abcd", same, 2},
		{"shorter body", "openai", "abcd", "abc", same, 2},
		{"no cache", "ollama", "abc", "abd", same, 2},
		{"no breakpoint", "anthropic", "abc", "abd", same, 2},
	} {
		tk := &countingTokenizer{}
		project(t, Session{Format: c.format, Turns: []Turn{{Body: []byte(c.first)}, {Body: []byte(c.second)}}}, models.ModelPrice{}, tk, c.rewrite)
		assert.Equal(t, c.want, tk.calls, c.name)
	}
}

// A body that extends the one before it shares all of it, and one that is
// its start shares itself.
func TestProjectBodyIsAPrefix(t *testing.T) {
	t.Parallel()
	long, short := bytes.Repeat([]byte("x"), 12000), bytes.Repeat([]byte("x"), 8000)
	for _, bodies := range [][2][]byte{{short, long}, {long, short}} {
		s := Session{Format: "google_ai", Turns: []Turn{{Body: bodies[0]}, {Body: bodies[1]}}}
		assert.Equal(t, 2000, project(t, s, models.ModelPrice{}, byteEstimate{}, nil).Usage.CacheRead)
	}
}

// The count reused for a body that extends the one before it is that of the
// rewritten body, not of the recorded one.
func TestProjectReusesTheRewrittenCount(t *testing.T) {
	t.Parallel()
	first := bytes.Repeat([]byte("x"), 12000)
	second := append(bytes.Clone(first), first...)
	half := func(b []byte) ([]byte, error) { return b[:len(b)/2], nil }
	s := Session{Format: "google_ai", Turns: []Turn{{Body: first}, {Body: second}}}
	got := project(t, s, models.ModelPrice{}, byteEstimate{}, half)
	assert.Equal(t, 1500, got.Usage.CacheRead)
	assert.Equal(t, 9000, got.TokensBefore)
	assert.Equal(t, 4500, got.TokensAfter)
}
