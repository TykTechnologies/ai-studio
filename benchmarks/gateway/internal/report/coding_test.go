package report

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/benchmarks/gateway/internal/coding"
	"github.com/TykTechnologies/midsommar/v2/benchmarks/gateway/internal/hubdb"
	"github.com/TykTechnologies/midsommar/v2/benchmarks/gateway/internal/run"
	"github.com/TykTechnologies/midsommar/v2/benchmarks/gateway/internal/sampler"
	"github.com/TykTechnologies/midsommar/v2/benchmarks/gateway/internal/scenario"
	"github.com/TykTechnologies/midsommar/v2/benchmarks/gateway/internal/sched"
)

func near(got, want float64) bool { return math.Abs(got-want) < 0.01*math.Abs(want) }

func TestSessionLoadCountsBothEdgesButPricesTheFirst(t *testing.T) {
	start := time.Unix(1000, 0)
	sc := &scenario.Scenario{Open: scenario.Open{Warmup: 10 * time.Second}, Cells: []scenario.Cell{{
		Name: "c", Coding: &coding.Spec{},
		Arms: []scenario.Arm{{Name: "a", Target: "gateway"}, {Name: "b", Target: run.SecondEdge}, {Name: "direct", Target: "mock"}},
	}}}
	cell := run.CellRecord{Name: "c", Started: start, Finished: start.Add(110 * time.Second)}
	var recs []rec
	for i := 0; i < 1000; i++ {
		recs = append(recs, rec{arm: "a", reqBytes: 2000, blocks: 10, newBlocks: 4, answerBlocks: 1}, rec{arm: "b", reqBytes: 4000, blocks: 30, newBlocks: 2, answerBlocks: 3},
			rec{arm: "direct", reqBytes: 1e6, blocks: 900, newBlocks: 900})
		if i%10 == 0 {
			recs = append(recs, rec{arm: "a", err: sched.Overflow}, rec{arm: "b", err: sched.Overflow})
		}
	}
	var samples []sampler.Sample
	for s := 0; s < 110; s++ {
		cpu := 0.05 * float64(s) // 0.05 cores
		if s < 10 {
			cpu = float64(s) - 9.5 // a busy warmup
		}
		samples = append(samples, sampler.Sample{T: start.Add(time.Duration(s) * time.Second).UnixNano(),
			Gateway: map[string]float64{"process_cpu_seconds_total": cpu}})
	}
	l := sessionLoad(sc, cell, recs, samples)
	if l == nil || l.Calls != 2000 || l.NotSent != 200 || !near(l.CallsPerS, 20) || !near(l.BodyKB.Mean, 3) || !near(l.Blocks.Mean, 20) ||
		!near(l.NewBlocksPerCall, 3) || !near(l.AnswerBlocksPerCall, 2) || !near(l.LedgerRowsPerCall, 6) || !near(l.LedgerRowsPerS, 120) {
		t.Fatalf("%+v", l)
	}
	// 0.05 cores for 100s over the first edge's 1000 calls.
	if !near(l.EdgeCPUMsPerCall, 5) {
		t.Errorf("%.3f ms per call, want 5", l.EdgeCPUMsPerCall)
	}
	sc.Cells[0].Coding = nil
	if sessionLoad(sc, cell, recs, samples) != nil {
		t.Error("another workload got a session section")
	}
}

func TestDrainText(t *testing.T) {
	for want, a := range map[string]run.Analytics{
		"No request log rows":       {Before: 5, After: 5, Expected: 9, Settled: true},
		"last request log rows":     {Before: 5, After: 14, Expected: 9, Settled: true},
		"still arriving 300s after": {Before: 5, After: 7, Expected: 9, DrainS: 300},
		"could not be counted":      {Before: 5, Err: "gone"},
	} {
		if got := drainText(&a); !strings.Contains(got, want) {
			t.Errorf("%+v: %q, want %q", a, got, want)
		}
	}
}

func TestHubGrowth(t *testing.T) {
	sc := &scenario.Scenario{Name: "t", Mode: "open", Baseline: "direct"}
	dir := writeRun(t, sc, 100, 0)
	if s, err := Write(dir); err != nil || s.Hub != nil {
		t.Fatalf("a run without samples: hub %+v, err %v", s.Hub, err)
	}
	var m run.Manifest
	if b, err := os.ReadFile(filepath.Join(dir, "manifest.json")); err != nil || json.Unmarshal(b, &m) != nil {
		t.Fatal("no manifest", err)
	}
	start := m.FinishedAt.Add(-time.Minute).UnixNano() // the load ends with sample 12
	f, err := os.Create(filepath.Join(dir, "hub.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for i := 0; i <= 24; i++ { // two minutes: rows in the second half minute, and more and faster after the load
		n := int64(min(max(i-6, 0), 6))*1000 + int64(min(max(i-12, 0), 2))*5000
		s := hubdb.Sample{T: start + int64(i)*5e9, Tables: map[string]hubdb.Table{
			"rows": {Inserted: 50 + n, Bytes: 1e6 + 200*n},
			"idle": {Inserted: 7, Bytes: 8192},
		}, Gauges: map[string]float64{"behind_s": float64(i)}}
		if i == 24 { // the last query failed
			s = hubdb.Sample{T: s.T, Err: "tables: gone"}
		}
		_ = enc.Encode(s)
	}
	f.Close()
	s, err := Write(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Hub.Tables) != 1 || s.Hub.Errors != 1 {
		t.Fatalf("%+v", s.Hub)
	}
	// The run's load lasted a minute (writeRun).
	r := s.Hub.Tables[0]
	if r.Inserted != 16000 || r.InsertedLate != 10000 || !near(r.PerS, 100) || !near(r.PeakPerS, 200) || !near(r.BytesPerRow, 200) || !near(r.GrowthMB, 3.2) {
		t.Errorf("%+v", r)
	}
	md, _ := os.ReadFile(filepath.Join(dir, "report.md"))
	for _, want := range []string{"Hub database", "| rows | 16000 | 10000 |", "behind_s", "1 of 25 samples had errors"} {
		if !strings.Contains(string(md), want) {
			t.Errorf("report lacks %q", want)
		}
	}
}
