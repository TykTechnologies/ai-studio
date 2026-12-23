package analytics

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readCSV(t *testing.T, b []byte) []map[string]string {
	t.Helper()
	all, err := csv.NewReader(bytes.NewReader(b)).ReadAll()
	require.NoError(t, err)
	require.NotEmpty(t, all)
	out := make([]map[string]string, 0, len(all)-1)
	for _, row := range all[1:] {
		m := map[string]string{}
		for i, h := range all[0] {
			m[h] = row[i]
		}
		out = append(out, m)
	}
	return out
}

type exportFixture struct {
	db         *gorm.DB
	p1, p2     *models.Project
	ann, bob   *models.User
	app        *models.App
	llm        *models.LLM
	start, end time.Time
}

func newExportFixture(t *testing.T, db *gorm.DB) *exportFixture {
	t.Helper()
	f := &exportFixture{db: db, start: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), end: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)}
	f.p1 = newStampProject(t, db, "APL-1")
	f.p2 = newStampProject(t, db, "APL-2")
	f.ann = &models.User{Email: "ann@x.io"}
	f.bob = &models.User{Email: "=bob@x.io"}
	require.NoError(t, db.Create(f.ann).Error)
	require.NoError(t, db.Create(f.bob).Error)
	f.app = &models.App{Name: "svc", UserID: f.ann.ID, ProjectID: &f.p1.ID}
	require.NoError(t, f.app.Create(db))
	f.llm = &models.LLM{Name: "gpt"}
	require.NoError(t, db.Create(f.llm).Error)
	return f
}

func (f *exportFixture) rec(t *testing.T, at time.Time, p *models.Project, code string, user *models.User, cost float64, tokens int, currency string) {
	t.Helper()
	r := &models.LLMChatRecord{
		TimeStamp: at, UserID: user.ID, AppID: f.app.ID, LLMID: f.llm.ID, Name: "gpt-x",
		PromptTokens: tokens, ResponseTokens: tokens, TotalTokens: 2 * tokens,
		Cost: cost, Currency: currency, InteractionType: models.ProxyInteraction, BudgetCode: code,
	}
	if p != nil {
		r.ProjectID = &p.ID
	}
	require.NoError(t, f.db.Create(r).Error)
}

// Chargeback rows add up to the records per period, project and code; a
// renamed code keeps its old rows under the old code; currencies stay apart;
// the member split sums to the same totals; records outside the range,
// without a project or of other projects are left out.
func TestWriteChargeback(t *testing.T) { testWriteChargeback(t, projectStampDB(t)) }

func testWriteChargeback(t *testing.T, db *gorm.DB) {
	f := newExportFixture(t, db)
	jan := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	feb := time.Date(2026, 2, 3, 9, 0, 0, 0, time.UTC)
	f.rec(t, jan, f.p1, "APL-1", f.ann, 15000, 10, "usd")
	f.rec(t, jan.Add(time.Hour), f.p1, "APL-1", f.bob, 5000, 5, "")
	f.rec(t, jan, f.p1, "APL-1", f.ann, 20000, 1, "EUR")
	// The code was renamed in February.
	f.rec(t, feb, f.p1, "APL-1-NEW", f.ann, 30000, 7, "USD")
	f.rec(t, feb, f.p2, "APL-2", f.bob, 12345, 3, "USD")
	f.rec(t, feb, nil, "", f.bob, 99999, 3, "USD")
	f.rec(t, f.end, f.p1, "APL-1-NEW", f.ann, 99999, 3, "USD")

	var buf bytes.Buffer
	filter := ProjectExportFilter{Start: f.start, End: f.end}
	require.NoError(t, WriteChargeback(context.Background(), f.db, filter, PeriodMonth, false, &buf))
	rows := readCSV(t, buf.Bytes())
	got := map[string]map[string]string{}
	for _, r := range rows {
		got[r["period_start"]+"/"+r["budget_code"]+"/"+r["currency"]] = r
	}
	require.Len(t, got, 4, buf.String())
	jusd := got["2026-01-01/APL-1/USD"]
	assert.Equal(t, "2026-01-31", jusd["period_end"])
	assert.Equal(t, "2", jusd["requests"])
	assert.Equal(t, "2.00000000", jusd["cost"])
	assert.Equal(t, "30", jusd["total_tokens"])
	assert.Equal(t, "APL-1", jusd["project_name"])
	assert.Equal(t, "2.00000000", got["2026-01-01/APL-1/EUR"]["cost"])
	renamed := got["2026-02-01/APL-1-NEW/USD"]
	assert.Equal(t, strconv.Itoa(int(f.p1.ID)), renamed["project_id"])
	assert.Equal(t, "3.00000000", renamed["cost"])
	assert.Equal(t, "2026-02-28", renamed["period_end"])
	assert.Equal(t, "1.23450000", got["2026-02-01/APL-2/USD"]["cost"])

	// Only p1, split by member.
	buf.Reset()
	filter.ProjectIDs = []uint{f.p1.ID}
	require.NoError(t, WriteChargeback(context.Background(), f.db, filter, PeriodMonth, true, &buf))
	rows = readCSV(t, buf.Bytes())
	require.Len(t, rows, 4, buf.String())
	byMember := map[string]string{}
	for _, r := range rows {
		assert.Equal(t, strconv.Itoa(int(f.p1.ID)), r["project_id"])
		byMember[r["period_start"]+"/"+r["currency"]+"/"+r["member_email"]] = r["cost"]
	}
	assert.Equal(t, "1.50000000", byMember["2026-01-01/USD/ann@x.io"])
	// A member email that reads as a formula is neutralised.
	assert.Equal(t, "0.50000000", byMember["2026-01-01/USD/'=bob@x.io"])

	// No readable projects: only the header.
	buf.Reset()
	filter.ProjectIDs = []uint{}
	require.NoError(t, WriteChargeback(context.Background(), f.db, filter, PeriodMonth, false, &buf))
	assert.Empty(t, readCSV(t, buf.Bytes()))
}

// Week and day periods; periods are cut to the range.
func TestWriteChargeback_Periods(t *testing.T) {
	assert.Equal(t, time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), PeriodStart(PeriodWeek, time.Date(2026, 1, 11, 23, 0, 0, 0, time.UTC)))
	assert.Equal(t, time.Date(2026, 1, 12, 0, 0, 0, 0, time.UTC), PeriodStart(PeriodWeek, time.Date(2026, 1, 12, 0, 0, 0, 0, time.UTC)))
	assert.Equal(t, time.Date(2026, 1, 11, 0, 0, 0, 0, time.UTC), PeriodStart(PeriodDay, time.Date(2026, 1, 11, 23, 0, 0, 0, time.UTC)))

	f := newExportFixture(t, projectStampDB(t))
	f.rec(t, time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC), f.p1, "APL-1", f.ann, 10000, 1, "USD") // Thursday
	f.rec(t, time.Date(2026, 1, 2, 1, 0, 0, 0, time.UTC), f.p1, "APL-1", f.ann, 10000, 1, "USD")
	var buf bytes.Buffer
	filter := ProjectExportFilter{Start: f.start, End: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)}
	require.NoError(t, WriteChargeback(context.Background(), f.db, filter, PeriodWeek, false, &buf))
	rows := readCSV(t, buf.Bytes())
	require.Len(t, rows, 1)
	// The ISO week starts on 29 December; the row is cut to the range.
	assert.Equal(t, "2026-01-01", rows[0]["period_start"])
	assert.Equal(t, "2026-01-02", rows[0]["period_end"])
	assert.Equal(t, "2", rows[0]["requests"])

	buf.Reset()
	require.NoError(t, WriteChargeback(context.Background(), f.db, filter, PeriodDay, false, &buf))
	assert.Len(t, readCSV(t, buf.Bytes()), 2)
	assert.Error(t, WriteChargeback(context.Background(), f.db, filter, "year", false, &buf))
}

// Costs have a fixed precision: a sum of fractional costs carries no float
// artefact (ten records of 0.12345678 sum to 1.2345678000000002 as floats).
func TestWriteChargeback_FixedPrecision(t *testing.T) {
	testWriteChargebackFixedPrecision(t, projectStampDB(t))
}

func testWriteChargebackFixedPrecision(t *testing.T, db *gorm.DB) {
	f := newExportFixture(t, db)
	at := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 10; i++ {
		f.rec(t, at, f.p1, "APL-1", f.ann, 1234.5678, 1, "USD")
	}
	var buf bytes.Buffer
	require.NoError(t, WriteChargeback(context.Background(), f.db, ProjectExportFilter{Start: f.start, End: f.end}, PeriodMonth, false, &buf))
	rows := readCSV(t, buf.Bytes())
	require.Len(t, rows, 1, buf.String())
	assert.Equal(t, "1.23456780", rows[0]["cost"])

	buf.Reset()
	require.NoError(t, WriteProjectRecords(context.Background(), f.db, ProjectExportFilter{Start: f.start, End: f.end}, &buf))
	rows = readCSV(t, buf.Bytes())
	require.Len(t, rows, 10)
	assert.Equal(t, "0.12345678", rows[0]["cost"])
}

// The record export has one row per record with its own budget code (as
// recorded, not the project's current code), names and the interaction.
func TestWriteProjectRecords(t *testing.T) { testWriteProjectRecords(t, projectStampDB(t)) }

func testWriteProjectRecords(t *testing.T, db *gorm.DB) {
	f := newExportFixture(t, db)
	jan := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	f.rec(t, jan, f.p1, "APL-1-OLD", f.ann, 15000, 10, "")
	f.rec(t, jan.Add(time.Minute), f.p2, "APL-2", f.bob, 5000, 5, "eur")
	f.rec(t, jan, nil, "", f.ann, 1, 1, "USD")
	require.NoError(t, f.db.Model(&models.LLMChatRecord{}).Where("project_id = ?", f.p1.ID).
		Updates(map[string]any{"request_id": "tyai_0123456789abcdef0123456789abcdef", "source": models.RecordSourceEdge}).Error)

	var buf bytes.Buffer
	require.NoError(t, WriteProjectRecords(context.Background(), f.db, ProjectExportFilter{Start: f.start, End: f.end}, &buf))
	rows := readCSV(t, buf.Bytes())
	require.Len(t, rows, 2, buf.String())
	r := rows[0]
	assert.Equal(t, "APL-1-OLD", r["budget_code"])
	assert.Equal(t, "APL-1", r["project_name"])
	assert.Equal(t, "ann@x.io", r["member_email"])
	assert.Equal(t, "svc", r["app_name"])
	assert.Equal(t, "gpt", r["llm_name"])
	assert.Equal(t, "gpt-x", r["model"])
	assert.Equal(t, "1.50000000", r["cost"])
	assert.Equal(t, "tyai_0123456789abcdef0123456789abcdef", r["request_id"])
	assert.Equal(t, "edge", r["source"])
	assert.Equal(t, "USD", r["currency"])
	assert.Equal(t, "api", r["interaction"])
	assert.Equal(t, "2026-01-10T12:00:00Z", r["time"])
	assert.Equal(t, "EUR", rows[1]["currency"])
	// Records without an id or source (chat, older records) export empty cells.
	assert.Equal(t, "", rows[1]["request_id"])
	assert.Equal(t, "", rows[1]["source"])
	assert.Equal(t, "'=bob@x.io", rows[1]["member_email"])

	buf.Reset()
	require.NoError(t, WriteProjectRecords(context.Background(), f.db, ProjectExportFilter{Start: f.start, End: f.end, ProjectIDs: []uint{f.p2.ID}}, &buf))
	rows = readCSV(t, buf.Bytes())
	require.Len(t, rows, 1)
	assert.Equal(t, "APL-2", rows[0]["budget_code"])
}

// heapWriter counts what passes through it and samples the live heap (after
// a GC) every 256 KB, keeping the highest.
type heapWriter struct {
	n, next int
	peak    uint64
}

func (w *heapWriter) Write(p []byte) (int, error) {
	w.n += len(p)
	if w.n >= w.next {
		w.next = w.n + 256<<10
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		w.peak = max(w.peak, m.HeapAlloc)
	}
	return len(p), nil
}

// Both exports stream: the live heap while writing does not grow with the
// number of records.
func TestProjectExports_Stream(t *testing.T) {
	if testing.Short() {
		t.Skip("inserts many records")
	}
	f := newExportFixture(t, projectStampDB(t))
	const n = 20000
	recs := make([]models.LLMChatRecord, n)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range recs {
		recs[i] = models.LLMChatRecord{
			TimeStamp: at.Add(time.Duration(i) * time.Minute), UserID: f.ann.ID, AppID: f.app.ID, LLMID: f.llm.ID,
			Name: fmt.Sprintf("model-%d-with-a-long-name-to-weigh-the-row", i), PromptTokens: 1, Cost: 1,
			ProjectID: &f.p1.ID, BudgetCode: "APL-1",
		}
	}
	require.NoError(t, f.db.CreateInBatches(recs, 200).Error)
	recs = nil
	filter := ProjectExportFilter{Start: f.start, End: f.end}

	peak := func(write func(io.Writer) error) (uint64, int) {
		runtime.GC()
		var before runtime.MemStats
		runtime.ReadMemStats(&before)
		w := &heapWriter{next: 256 << 10}
		require.NoError(t, write(w))
		if w.peak < before.HeapAlloc {
			return 0, w.n
		}
		return w.peak - before.HeapAlloc, w.n
	}
	grown, written := peak(func(w io.Writer) error { return WriteProjectRecords(context.Background(), f.db, filter, w) })
	// The CSV is several MB; what stays on the heap is a small fraction.
	assert.Greater(t, written, 2_000_000)
	t.Logf("heap grew %d while writing %d bytes", grown, written)
	assert.Less(t, grown, uint64(written/2), "record export holds rows in memory")

	var buf bytes.Buffer
	require.NoError(t, WriteChargeback(context.Background(), f.db, filter, PeriodDay, false, &buf))
	rows := readCSV(t, buf.Bytes())
	total := 0
	for _, r := range rows {
		c, err := strconv.Atoi(r["requests"])
		require.NoError(t, err)
		total += c
	}
	assert.Equal(t, n, total)
	assert.Len(t, rows, 14) // 20000 minutes is 13.9 days
}

// Both exports on Postgres, each in a schema of its own, when DATABASE_URL
// is set (the CI Postgres suite sets it).
func TestProjectExports_Postgres(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set")
	}
	cfg := &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)}
	for name, run := range map[string]func(*testing.T, *gorm.DB){
		"chargeback": testWriteChargeback,
		"records":    testWriteProjectRecords,
		"precision":  testWriteChargebackFixedPrecision,
	} {
		t.Run(name, func(t *testing.T) {
			admin, err := gorm.Open(postgres.Open(dsn), cfg)
			require.NoError(t, err)
			pgtest.CloseAtEnd(t, admin)
			schema := fmt.Sprintf("project_export_%d", time.Now().UnixNano())
			require.NoError(t, admin.Exec("CREATE SCHEMA "+schema).Error)
			t.Cleanup(func() { admin.Exec("DROP SCHEMA " + schema + " CASCADE") })
			sep := "?"
			if strings.Contains(dsn, "?") {
				sep = "&"
			}
			db, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+schema), cfg)
			require.NoError(t, err)
			pgtest.CloseAtEnd(t, db)
			require.NoError(t, models.InitModels(db))
			run(t, db)
		})
	}
}
