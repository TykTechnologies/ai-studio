package compress

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/costmodel"
	"github.com/TykTechnologies/midsommar/v2/pkg/promptcompress/config"
)

// pluginGolden is testdata/plugin_golden.json.gz: what the plugin's own code
// gives (testdata/README.md), by policy and then by corpus entry or session.
type pluginGolden struct {
	Config json.RawMessage `json:"config"`
	Bodies map[string]map[string]struct {
		In, Out string // hashes
		Report  json.RawMessage
	} `json:"bodies"`
	Sessions map[string]map[string]struct {
		TokensBefore int             `json:"tokens_before"`
		TokensAfter  int             `json:"tokens_after"`
		Usage        costmodel.Usage `json:"usage"`
		Cost         float64         `json:"cost"`
	} `json:"sessions"`
}

func loadGolden(t *testing.T) (pluginGolden, *config.Config) {
	t.Helper()
	f, err := os.Open("testdata/plugin_golden.json.gz")
	require.NoError(t, err)
	defer f.Close()
	zr, err := gzip.NewReader(f)
	require.NoError(t, err)
	raw, err := io.ReadAll(zr)
	require.NoError(t, err)
	var g pluginGolden
	require.NoError(t, json.Unmarshal(raw, &g))
	cfg, err := config.ParseJSON(g.Config)
	require.NoError(t, err)
	require.Len(t, g.Bodies, 6)
	return g, cfg
}

func shortHash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// Every corpus body, and the last body of every session, compresses to the
// plugin's bytes with the plugin's report, under each policy.
func TestCompressMatchesPlugin(t *testing.T) {
	g, cfg := loadGolden(t)
	m := loadCorpus(t)
	for name, want := range g.Bodies {
		p, ok := cfg.Policy(name)
		require.True(t, ok)
		require.Len(t, want, len(m.Entries)+len(m.Sessions))
		c, changed := New(Options{}), 0
		check := func(entry, format string, body []byte) {
			w := want[entry]
			require.Equal(t, w.In, shortHash(body), "%s: the corpus differs from the plugin's", entry)
			out, rep := c.Compress(Input{Format: format, Body: body, Policy: p})
			assert.Equal(t, w.Out, shortHash(out), "%s/%s", name, entry)
			got, err := json.Marshal(rep)
			require.NoError(t, err)
			assert.JSONEq(t, string(w.Report), string(got), "%s/%s", name, entry)
			if !bytes.Equal(out, body) {
				changed++
			}
		}
		for _, e := range m.Entries {
			check(e.Name, e.Format, e.Body())
		}
		for _, s := range m.Sessions {
			bodies := s.Bodies()
			check(s.Name, s.Format, bodies[len(bodies)-1])
		}
		assert.Greater(t, changed, 5, "%s compresses too little to prove anything", name)
	}
}

// The plugin's illustrative prices.
var pluginPrices = map[string]models.ModelPrice{
	"anthropic":        {Vendor: "anthropic", CPIT: 3e-6, CPT: 15e-6, CacheWritePT: 3.75e-6, CacheReadPT: 0.30e-6},
	"bedrock":          {Vendor: "bedrock", CPIT: 3e-6, CPT: 15e-6, CacheWritePT: 3.75e-6, CacheReadPT: 0.30e-6},
	"openai":           {Vendor: "openai", CPIT: 2e-6, CPT: 8e-6, CacheReadPT: 0.5e-6},
	"openai_responses": {Vendor: "openai", CPIT: 1.25e-6, CPT: 10e-6, CacheReadPT: 0.125e-6},
}

// Compressing a whole session through costmodel costs what the plugin's
// replay says. With -short only under two policies, as whole sessions
// are slow under -race; TestCompressMatchesPlugin always has all six.
func TestRewriteProjectionMatchesPlugin(t *testing.T) {
	g, cfg := loadGolden(t)
	sessions := loadCorpus(t).Sessions
	for name, want := range g.Sessions {
		if testing.Short() && name != "l2" && name != "all3" {
			continue
		}
		p, ok := cfg.Policy(name)
		require.True(t, ok)
		require.Len(t, want, len(sessions))
		c := New(Options{})
		for _, s := range sessions {
			t.Run(name+"/"+s.Name, func(t *testing.T) {
				t.Parallel()
				w, ok := want[s.Name]
				require.True(t, ok)
				sess := costmodel.Session{Format: s.Format, Chained: s.History == "previous_response_id"}
				for _, b := range s.Bodies() {
					sess.Turns = append(sess.Turns, costmodel.Turn{Body: b, OutputTokens: 400})
				}
				got, err := costmodel.Project(context.Background(), sess, pluginPrices[s.Format], bytesPerFour{}, c.Rewrite(s.Format, cfg, p, false))
				require.NoError(t, err)
				assert.Zero(t, got.FailedTurns)
				assert.Equal(t, w.TokensBefore, got.TokensBefore)
				assert.Equal(t, w.TokensAfter, got.TokensAfter)
				assert.Equal(t, w.Usage, got.Usage)
				assert.InDelta(t, w.Cost, got.Cost, 1e-9)
			})
		}
	}
}

// bytesPerFour is the plugin's tokenizer-free estimate.
type bytesPerFour struct{}

func (bytesPerFour) Name() string       { return "bytes/4" }
func (bytesPerFour) Count(s string) int { return (len(s) + 3) / 4 }

// An unreadable or unsupported body, or no policy, keeps the body.
func TestRewriteKeepsWhatItCannotCompress(t *testing.T) {
	c := New(Options{})
	for _, body := range []string{`{not json`, `{"messages":[]}`} {
		for _, p := range []*config.Policy{nil, config.DefaultPolicy()} {
			for _, format := range []string{"openai", "unknown"} {
				out, err := c.Rewrite(format, config.Default(), p, false)([]byte(body))
				require.NoError(t, err)
				assert.Equal(t, body, string(out))
			}
		}
	}
}
