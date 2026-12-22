package report

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/benchmarks/gateway/internal/hubdb"
	"github.com/TykTechnologies/midsommar/v2/benchmarks/gateway/internal/run"
	"github.com/TykTechnologies/midsommar/v2/benchmarks/gateway/internal/sampler"
	"github.com/TykTechnologies/midsommar/v2/benchmarks/gateway/internal/scenario"
	"github.com/TykTechnologies/midsommar/v2/benchmarks/gateway/internal/stats"
)

// SessionLoad is what a coding cell offered to the gateways, all edges
// together and without the warmup.
type SessionLoad struct {
	Calls     int           `json:"calls"`
	CallsPerS float64       `json:"calls_per_s"`
	BodyKB    stats.Summary `json:"body_kb"`
	Blocks    stats.Summary `json:"blocks"`
	// NewBlocksPerCall includes a new session's whole first request.
	NewBlocksPerCall float64 `json:"new_blocks_per_call"`
	// LedgerRowsPerS is one row per call and one per new block, the
	// context ledger's design; it is offered load, not a measurement.
	LedgerRowsPerS float64 `json:"ledger_rows_per_s"`
	// EdgeCPUMsPerCall is the first edge's whole CPU time over its calls.
	EdgeCPUMsPerCall float64 `json:"edge_cpu_ms_per_call"`
}

func sessionLoad(sc *scenario.Scenario, cell run.CellRecord, recs []rec, samples []sampler.Sample) *SessionLoad {
	target := map[string]string{}
	coding := false
	for _, c := range sc.Cells {
		if c.Name == cell.Name {
			coding = c.Coding != nil
			for _, a := range c.Arms {
				target[a.Name] = a.Target
			}
		}
	}
	if !coding {
		return nil
	}
	from := cell.Started.Add(sc.Open.Warmup)
	dur := cell.Finished.Sub(from).Seconds()
	l := &SessionLoad{}
	var kb, blocks []float64
	added, firstEdge := 0, 0
	for _, r := range recs {
		switch target[r.arm] {
		case "gateway":
			firstEdge++
		case run.SecondEdge:
		default:
			continue
		}
		l.Calls++
		added += r.newBlocks
		kb = append(kb, float64(r.reqBytes)/1000)
		blocks = append(blocks, float64(r.blocks))
	}
	l.BodyKB, l.Blocks = stats.Summarize(kb), stats.Summarize(blocks)
	if l.Calls > 0 && dur > 0 {
		l.CallsPerS = float64(l.Calls) / dur
		l.NewBlocksPerCall = float64(added) / float64(l.Calls)
		l.LedgerRowsPerS = l.CallsPerS * (1 + l.NewBlocksPerCall)
	}
	var first, last float64
	var firstT, lastT int64
	for _, s := range samples {
		cpu, ok := s.Gateway["process_cpu_seconds_total"]
		if !ok || s.T < from.UnixNano() || s.T > cell.Finished.UnixNano() {
			continue
		}
		if firstT == 0 {
			first, firstT = cpu, s.T
		}
		last, lastT = cpu, s.T
	}
	if firstEdge > 0 && lastT > firstT {
		// The samples cover a little less than the calls do.
		cores := (last - first) / (float64(lastT-firstT) / 1e9)
		l.EdgeCPUMsPerCall = 1000 * cores * dur / float64(firstEdge)
	}
	return l
}

// Hub is what Studio's database did during the run.
type Hub struct {
	Samples int                      `json:"samples"`
	Tables  []HubTable               `json:"tables"`
	Gauges  map[string]stats.Summary `json:"gauges,omitempty"`
	Errors  int                      `json:"errors,omitempty"`
}

// HubTable is one table's growth from the first sample to the last, which is
// taken when the edges' last rows have arrived.
type HubTable struct {
	Name     string `json:"name"`
	Inserted int64  `json:"inserted"`
	Updated  int64  `json:"updated"`
	// PerS is Inserted over the length of the load, PeakPerS the busiest
	// hubPeakWindow.
	PerS        float64 `json:"inserted_per_s"`
	PeakPerS    float64 `json:"peak_inserted_per_s"`
	GrowthMB    float64 `json:"growth_mb"`
	BytesPerRow float64 `json:"bytes_per_row"`
}

// Edges send their analytics in pulses, 10 seconds apart in this stack, so a
// shorter window would show the pulse and not the rate.
const hubPeakWindow = 30 * time.Second

func analyzeHub(path string, cells []run.CellRecord) (*Hub, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := &Hub{Gauges: map[string]stats.Summary{}}
	var all []hubdb.Sample
	gauges := map[string][]float64{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	for sc.Scan() {
		var s hubdb.Sample
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		h.Samples++
		if s.Err != "" {
			h.Errors++
		}
		for k, v := range s.Gauges {
			gauges[k] = append(gauges[k], v)
		}
		// Without tables the query failed; it says nothing about them.
		if len(s.Tables) > 0 {
			all = append(all, s)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for k, v := range gauges {
		h.Gauges[k] = stats.Summarize(v)
	}
	if len(all) < 2 || len(cells) == 0 {
		return h, nil
	}
	load := cells[len(cells)-1].Finished.Sub(cells[0].Started).Seconds()
	first, last := all[0], all[len(all)-1]
	for name, end := range last.Tables {
		start := first.Tables[name]
		t := HubTable{Name: name, Inserted: end.Inserted - start.Inserted, Updated: end.Updated - start.Updated,
			GrowthMB: float64(end.Bytes-start.Bytes) / 1e6}
		if t.Inserted <= 0 && t.Updated <= 0 {
			continue
		}
		if t.Inserted > 0 {
			t.BytesPerRow = float64(end.Bytes-start.Bytes) / float64(t.Inserted)
		}
		if load > 0 {
			t.PerS = float64(t.Inserted) / load
		}
		for i, j := 0, 0; j < len(all); j++ {
			for i+1 < j && all[j].T-all[i+1].T >= int64(hubPeakWindow) {
				i++
			}
			if d := all[j].T - all[i].T; d >= int64(hubPeakWindow) {
				n := all[j].Tables[name].Inserted - all[i].Tables[name].Inserted
				t.PeakPerS = max(t.PeakPerS, float64(n)/(float64(d)/1e9))
			}
		}
		h.Tables = append(h.Tables, t)
	}
	sort.Slice(h.Tables, func(i, j int) bool {
		a, b := h.Tables[i], h.Tables[j]
		if a.Inserted+a.Updated != b.Inserted+b.Updated {
			return a.Inserted+a.Updated > b.Inserted+b.Updated
		}
		return a.Name < b.Name
	})
	return h, nil
}

func addSessionLoad(d *document, l *SessionLoad) {
	d.add(heading{3, "Coding sessions offered (all edges)"}, table{[]string{"", ""}, [][]string{
		{"Calls (per second)", fmt.Sprintf("%d (%s)", l.Calls, f1(l.CallsPerS))},
		{"Request body KB mean / p50 / p99", fmt.Sprintf("%s / %s / %s", f0(l.BodyKB.Mean), f0(l.BodyKB.P50), f0(l.BodyKB.P99))},
		{"Blocks per request mean / p50 / p99", fmt.Sprintf("%s / %s / %s", f0(l.Blocks.Mean), f0(l.Blocks.P50), f0(l.Blocks.P99))},
		{"New blocks per call", f2(l.NewBlocksPerCall)},
		{"Context ledger rows per second this asks for", f0(l.LedgerRowsPerS)},
		{"First edge: CPU ms per call", f2(l.EdgeCPUMsPerCall)},
	}}, para{"Ledger rows are one per call and one per new block, computed from the requests; what the hub stored is in " +
		"the hub database section. CPU per call is everything the edge process did. To price one feature, compare runs " +
		"of this scenario on edge builds with and without it."})
}

func addHub(d *document, h *Hub, a *run.Analytics) {
	d.add(heading{2, "Hub database"})
	if h.Errors > 0 {
		d.add(note{false, fmt.Sprintf("%d of %d samples had errors, see hub.jsonl", h.Errors, h.Samples)})
	}
	if a != nil {
		d.add(para{fmt.Sprintf("The last request log rows arrived %.0fs after the load ended.", a.DrainS)})
	}
	var rows [][]string
	for _, t := range h.Tables {
		rows = append(rows, []string{t.Name, fmt.Sprint(t.Inserted), fmt.Sprint(t.Updated), f1(t.PerS), f1(t.PeakPerS), f1(t.GrowthMB), f0(t.BytesPerRow)})
	}
	d.add(table{[]string{"Table", "Rows inserted", "Rows updated", "Inserted/s", "Peak inserted/s", "Growth MB", "Bytes per row"}, rows},
		para{fmt.Sprintf("Inserted/s is over the length of the load, warmup included; the peak is the busiest %.0fs. "+
			"Sizes include indexes; a small table's bytes per row are mostly page rounding.", hubPeakWindow.Seconds())})
	if len(h.Gauges) > 0 {
		var g [][]string
		for k, v := range h.Gauges {
			g = append(g, []string{k, f1(v.P50), f1(v.P99), f1(v.Max)})
		}
		sort.Slice(g, func(i, j int) bool { return strings.Compare(g[i][0], g[j][0]) < 0 })
		d.add(table{[]string{"Gauge", "p50", "p99", "Max"}, g})
	}
}
