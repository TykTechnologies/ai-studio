package coding

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/mockllm"
)

func testSpec() Spec {
	return Spec{Seed: 7, Sessions: 40, MinBlocks: 40, MaxBlocks: 200, Tools: 5, StaticBytes: 6000,
		TextBytes: 80, ResultBytes: 300, ParallelShare: 0.19, ParallelMax: 8, TurnShare: 0.1,
		SubagentShare: 0.3, OpenCodeShare: 0.3}
}

func newGen(t testing.TB, s Spec, salt string) *Generator {
	t.Helper()
	g, err := New(s, "m", salt)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

type body struct {
	Model  string `json:"model"`
	System []any  `json:"system"`
	Tools  []any  `json:"tools"`
	Msgs   []struct {
		Role    string `json:"role"`
		Content []struct {
			Type      string `json:"type"`
			ID        string `json:"id"`
			ToolUseID string `json:"tool_use_id"`
		} `json:"content"`
	} `json:"messages"`
}

// Each thread's calls must look like a harness's: valid Messages bodies that
// resend the history byte for byte, with headers the gateway recognises.
func TestSessionsResendTheirHistory(t *testing.T) {
	g := newGen(t, testSpec(), "gateway")
	answers := map[string]int{} // thread -> blocks of the last answer
	last := map[string][]byte{} // thread -> previous messages, without the closing brackets
	classes := map[string]int{}
	appends, appended, rewrites, answered := 0, 0, 0, 0
	for i := 0; i < 8000; i++ {
		c := g.Next()
		var b body
		if err := json.Unmarshal(c.Body, &b); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		n, open, resent := 0, map[string]bool{}, 0
		for m, msg := range b.Msgs {
			if want := []string{"user", "assistant"}[m%2]; msg.Role != want {
				t.Fatalf("call %d: message %d has role %s", i, m, msg.Role)
			}
			if m == len(b.Msgs)-2 {
				resent = len(msg.Content)
			}
			for _, bl := range msg.Content {
				n++
				switch bl.Type {
				case "tool_use":
					open[bl.ID] = true
				case "tool_result":
					if !open[bl.ToolUseID] {
						t.Fatalf("call %d: result for unknown call %s", i, bl.ToolUseID)
					}
					delete(open, bl.ToolUseID)
				}
			}
		}
		if len(open) > 0 || len(b.Msgs)%2 != 1 {
			t.Fatalf("call %d: ends with unanswered tool calls or an assistant message", i)
		}
		if got := n + len(b.System) + len(b.Tools); got != c.Blocks {
			t.Fatalf("call %d: %d blocks, says %d", i, got, c.Blocks)
		}

		h := http.Header{}
		for k, v := range c.Header {
			h.Set(k, v)
		}
		a := agentident.Detect(h)
		call := a.Call(h)
		if call == nil || a.SessionID(h) == "" || len(call.Invalid) > 0 {
			t.Fatalf("call %d: headers not recognised: %v (%+v)", i, c.Header, call)
		}
		classes[call.RequestClass]++
		if call.ParentSessionID != "" {
			classes["child session"]++
		}

		msgs := c.Body[bytes.Index(c.Body, []byte(`"messages":`)):]
		msgs = msgs[:len(msgs)-len(`]}]}`)]
		key := a.SessionID(h) + "/" + call.SubagentID
		if prev, ok := last[key]; ok {
			if bytes.HasPrefix(msgs, prev) {
				if resent != answers[key] {
					t.Fatalf("call %d: resends an answer of %d blocks, the last one had %d", i, resent, answers[key])
				}
				if call.RequestClass != agentident.ClassCompaction {
					appends++
					appended += c.NewBlocks
				}
			} else {
				rewrites++
			}
		} else if c.NewBlocks != c.Blocks {
			t.Fatalf("call %d: a first call says %d of %d blocks are new", i, c.NewBlocks, c.Blocks)
		}
		last[key], answers[key] = bytes.Clone(msgs), c.AnswerBlocks
		p, err := mockllm.ParseProfile(mockllm.DefaultProfile(), c.Header[mockllm.ProfileHeader])
		if err != nil || c.AnswerBlocks < 1 || p.NoText != (p.ToolCalls == c.AnswerBlocks) {
			t.Fatalf("call %d: asks for %+v (%v), says %d blocks", i, p, err, c.AnswerBlocks)
		}
		answered += c.AnswerBlocks
	}
	for _, want := range []string{"main", "subagent", "compaction", "child session"} {
		if classes[want] == 0 {
			t.Errorf("no %s calls: %v", want, classes)
		}
	}
	if rewrites == 0 || rewrites > classes["compaction"] {
		t.Errorf("%d rewritten histories for %d compactions", rewrites, classes["compaction"])
	}
	// The design assumes about 4 new blocks per call.
	if mean := float64(appended) / float64(appends); mean < 3.4 || mean > 4.2 {
		t.Errorf("%.2f new blocks per append", mean)
	}
	if mean := float64(answered) / 8000; mean < 1.8 || mean > 2.4 {
		t.Errorf("%.2f blocks per answer", mean)
	}
}

func TestSeedAndSaltMakeTheSessions(t *testing.T) {
	a, b, other := newGen(t, testSpec(), "x"), newGen(t, testSpec(), "x"), newGen(t, testSpec(), "y")
	for i := 0; i < 500; i++ {
		x, y, z := a.Next(), b.Next(), other.Next()
		if !bytes.Equal(x.Body, y.Body) {
			t.Fatalf("call %d differs for the same seed and salt", i)
		}
		if bytes.Equal(x.Body, z.Body) {
			t.Fatalf("call %d is the same for another salt", i)
		}
	}
}

func TestMeanBlocksPerRequest(t *testing.T) {
	s := testSpec()
	s.Sessions, s.SubagentShare = 500, 0
	g := newGen(t, s, "x")
	sum := func(calls int) float64 {
		n := 0
		for range calls {
			n += g.Next().Blocks - g.nStatic
		}
		return float64(n) / float64(calls)
	}
	want := float64(s.MinBlocks+s.MaxBlocks) / 4
	// The first round must already look like a stationary mix.
	first, later := sum(500), sum(50000)
	for name, got := range map[string]float64{"first round": first, "later": later} {
		if got < 0.8*want || got > 1.25*want {
			t.Errorf("%s: %.0f blocks per request, want about %.0f", name, got, want)
		}
	}
}

func TestSpecValidate(t *testing.T) {
	for name, change := range map[string]func(*Spec){
		"no sessions":       func(s *Spec) { s.Sessions = 0 },
		"limits reversed":   func(s *Spec) { s.MaxBlocks = s.MinBlocks - 1 },
		"no tools":          func(s *Spec) { s.Tools = 0 },
		"share above one":   func(s *Spec) { s.TurnShare = 1.5 },
		"parallel of none":  func(s *Spec) { s.ParallelMax = 1 },
		"few blocks":        func(s *Spec) { s.MinBlocks = 7 },
		"no text":           func(s *Spec) { s.TextBytes = 0 },
		"too many tools":    func(s *Spec) { s.Tools = maxTools + 1 },
		"too many sessions": func(s *Spec) { s.Sessions = maxSessions + 1 },
		"sessions too long": func(s *Spec) { s.MaxBlocks = maxBlocks + 1 },
		"too much to hold":  func(s *Spec) { s.Sessions, s.MaxBlocks = maxHeld/maxBlocks+1, maxBlocks },
		"too many calls":    func(s *Spec) { s.ParallelMax = maxParallel + 1 },
		"huge results":      func(s *Spec) { s.ResultBytes = maxMean + 1 },
		"negative share":    func(s *Spec) { s.SubagentShare = -0.1 },
		"share not number":  func(s *Spec) { s.OpenCodeShare = math.NaN() },
	} {
		s := testSpec()
		change(&s)
		if _, err := New(s, "m", "x"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The largest block of any kind must fit in the filler, wherever it starts.
func TestLargestBlocksFit(t *testing.T) {
	for name, change := range map[string]func(*Spec){
		"equal sizes":  func(s *Spec) { s.StaticBytes, s.TextBytes, s.ResultBytes = 1000, 1000, 1000 },
		"long texts":   func(s *Spec) { s.StaticBytes, s.TextBytes, s.ResultBytes = 1, 5000, 1 },
		"long results": func(s *Spec) { s.StaticBytes, s.TextBytes, s.ResultBytes = 1, 1, 5000 },
	} {
		t.Run(name, func(t *testing.T) {
			s := testSpec()
			// Short sessions, so that many of the calls are compactions.
			s.Sessions, s.MinBlocks, s.MaxBlocks = 10, 8, 8
			change(&s)
			g := newGen(t, s, "x")
			for range 3000 {
				g.Next()
			}
			// Reaching the limit by chance takes long, so compare as well.
			if need := spread - 1 + s.maxBlock(); len(g.filler) < need {
				t.Errorf("%d bytes of filler, the largest block needs %d", len(g.filler), need)
			}
		})
	}
}

func TestMostToolsFit(t *testing.T) {
	s := testSpec()
	s.StaticBytes, s.TextBytes, s.ResultBytes, s.Tools = 1, 1, 1, maxTools
	newGen(t, s, "x").Next()
}

func BenchmarkNext(b *testing.B) {
	s := testSpec()
	s.Sessions, s.MinBlocks, s.MaxBlocks, s.StaticBytes, s.TextBytes, s.ResultBytes = 200, 60, 900, 90000, 300, 5000
	g := newGen(b, s, "x")
	b.ReportAllocs()
	for b.Loop() {
		c := g.Next()
		b.SetBytes(int64(len(c.Body)))
	}
}
