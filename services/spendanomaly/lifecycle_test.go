package spendanomaly

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// t0 is the start of an evaluated hour; runs happen at hour end + 5 min.
var t0 = time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC)

var app7 = Scope{Type: ScopeApp, ID: 7, Name: "Support bot", ExternalID: "apps/support-bot"}

// testClock is a settable clock.
type testClock struct{ t time.Time }

func (c *testClock) now() time.Time { return c.t }

func newTestStore(db *gorm.DB) (*Store, *testClock) {
	clk := &testClock{t: t0.Add(65 * time.Minute)}
	s := NewStore(db)
	s.now = clk.now
	s.siteURL = func() string { return "https://studio.example.com/" }
	s.edition = EditionCommunity
	return s, clk
}

func hourWindow(start time.Time) Window {
	return Window{Granularity: detect.GranularityHour, Start: start, End: start.Add(time.Hour)}
}

func dayWindow(start time.Time) Window {
	d := start.Truncate(24 * time.Hour)
	return Window{Granularity: detect.GranularityDay, Start: d, End: d.Add(24 * time.Hour)}
}

// breach is a cost candidate of scope with the given excess (cost ×10000)
// over an expected of 2000.
func breach(scope Scope, typ AnomalyType, win Window, excess float64) Candidate {
	return Candidate{
		Scope: scope, Currency: "USD", Metric: detect.MetricCost, Type: typ, Window: win,
		Verdict: Verdict{
			Candidate: true, Expected: 2000, BandUpper: 12000, Floor: 10000, Actual: 2000 + excess,
			Excess: excess, DeviationPct: excess / 2000 * 100,
			Severity: detect.SeverityHigh, Confidence: detect.ConfidenceNormal, Driver: detect.DriverVolume,
		},
	}
}

func hourly(start time.Time, cands []Candidate, inBand ...InBand) RunResult {
	return RunResult{Kind: RunHourly, At: start.Add(65 * time.Minute), Window: hourWindow(start), Candidates: cands, InBand: inBand}
}

func inBand(scope Scope, win Window) InBand {
	return InBand{Scope: scope, Currency: "USD", Metric: detect.MetricCost, Window: win}
}

func outbox(t *testing.T, db *gorm.DB) []models.SpendAnomalyOutbox {
	t.Helper()
	var rows []models.SpendAnomalyOutbox
	require.NoError(t, db.Order("created_at, event_id").Find(&rows).Error)
	return rows
}

func topics(rows []models.SpendAnomalyOutbox) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Topic
	}
	return out
}

func anomalies(t *testing.T, db *gorm.DB) []models.SpendAnomaly {
	t.Helper()
	var rows []models.SpendAnomaly
	require.NoError(t, db.Order("id").Find(&rows).Error)
	return rows
}

func decode(t *testing.T, row models.SpendAnomalyOutbox) EventV1 {
	t.Helper()
	res := validate(t, []byte(row.Payload))
	require.True(t, res.Valid(), "%v", res.Errors())
	var ev EventV1
	require.NoError(t, json.Unmarshal([]byte(row.Payload), &ev))
	require.Equal(t, row.EventID, ev.EventID)
	require.Equal(t, row.Topic, ev.Topic)
	return ev
}

func TestApplyOpensAnomaly_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		c := breach(app7, TypeHourly, hourWindow(t0), 13000)
		c.Contributors = []Contributor{{Dimension: "model", Value: "gpt-4o", Expected: 1000, Actual: 14000}}
		c.Budget = &Budget{HasBudget: true, Limit: ptr(500.0), PctUsed: ptr(12.5)}
		require.NoError(t, s.Apply(ctx, hourly(t0, []Candidate{c})))

		got := anomalies(t, db)
		require.Len(t, got, 1)
		a := got[0]
		assert.Equal(t, models.SpendAnomalyStatusOpen, a.Status)
		assert.Equal(t, "Support bot", a.ScopeName)
		assert.Equal(t, 13000.0, a.LastAlertedExcess)
		assert.True(t, a.OpenedAt.Equal(t0.Add(65*time.Minute)))

		rows := outbox(t, db)
		require.Equal(t, []string{TopicOpened}, topics(rows))
		ev := decode(t, rows[0])
		assert.Equal(t, a.ID, ev.AnomalyID)
		assert.InDelta(t, 1.3, ev.Excess, 1e-9, "cost in currency units")
		assert.InDelta(t, 0.2, ev.Expected, 1e-9)
		assert.InDelta(t, 1.4, ev.Contributors[0].Actual, 1e-9)
		assert.Equal(t, "https://studio.example.com/admin/spend-anomalies/"+strconv.FormatUint(uint64(a.ID), 10), ev.URL)
		assert.Equal(t, EditionCommunity, ev.Edition)
		assert.False(t, ev.NewActivity)
		assert.Nil(t, ev.Projected)
		assert.True(t, ev.Budget.HasBudget)

		var ex []models.SpendAnomalyExclusion
		require.NoError(t, db.Find(&ex).Error)
		require.Len(t, ex, 1)
		assert.Equal(t, models.SpendExclusionAnomalous, ex[0].Reason)
		assert.True(t, ex[0].WindowStart.Equal(t0))

		var st models.SpendAnomalyState
		require.NoError(t, db.Take(&st, models.SpendAnomalyStateID).Error)
		require.NotNil(t, st.HourWatermark)
		assert.True(t, st.HourWatermark.Equal(t0))
	})
}

// Escalation needs twice the excess last alerted on; smaller breaches update
// the numbers silently and reset the in-band count.
func TestApplyEscalatesOnlyAtTwiceTheExcess_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		h := t0
		require.NoError(t, s.Apply(ctx, hourly(h, []Candidate{breach(app7, TypeHourly, hourWindow(h), 10000)})))
		h = h.Add(time.Hour)
		require.NoError(t, s.Apply(ctx, hourly(h, nil, inBand(app7, hourWindow(h)))))
		h = h.Add(time.Hour)
		require.NoError(t, s.Apply(ctx, hourly(h, []Candidate{breach(app7, TypeHourly, hourWindow(h), 19999)})))
		a := anomalies(t, db)[0]
		assert.Equal(t, 0, a.InBandCount, "a breach resets the in-band count")
		assert.Equal(t, 19999.0, a.Excess)
		assert.Equal(t, 10000.0, a.LastAlertedExcess)
		assert.True(t, a.WindowStart.Equal(t0), "the anomaly keeps its window")

		h = h.Add(time.Hour)
		require.NoError(t, s.Apply(ctx, hourly(h, []Candidate{breach(app7, TypeHourly, hourWindow(h), 20000)})))
		a = anomalies(t, db)[0]
		assert.Equal(t, 20000.0, a.LastAlertedExcess)
		assert.Equal(t, []string{TopicOpened, TopicEscalated}, topics(outbox(t, db)))
		assert.Len(t, anomalies(t, db), 1)
	})
}

// Three consecutive in-band windows of the anomaly's granularity resolve it
// (back_in_band); windows of another granularity do not count.
func TestApplyResolvesBackInBand_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		require.NoError(t, s.Apply(ctx, hourly(t0, []Candidate{breach(app7, TypeHourly, hourWindow(t0), 10000)})))
		for i := 1; i <= 2; i++ {
			h := t0.Add(time.Duration(i) * time.Hour)
			require.NoError(t, s.Apply(ctx, hourly(h, nil, inBand(app7, hourWindow(h)))))
		}
		// A daily in-band window and a token in-band window are not hourly cost.
		day := RunResult{Kind: RunDaily, At: t0.Add(36 * time.Hour), Window: dayWindow(t0), InBand: []InBand{inBand(app7, dayWindow(t0))}}
		require.NoError(t, s.Apply(ctx, day))
		tok := inBand(app7, hourWindow(t0.Add(3*time.Hour)))
		tok.Metric = detect.MetricTokens
		require.NoError(t, s.Apply(ctx, hourly(t0.Add(3*time.Hour), nil, tok)))
		assert.Equal(t, 2, anomalies(t, db)[0].InBandCount)

		h := t0.Add(4 * time.Hour)
		require.NoError(t, s.Apply(ctx, hourly(h, nil, inBand(app7, hourWindow(h)))))
		a := anomalies(t, db)[0]
		assert.Equal(t, models.SpendAnomalyStatusResolved, a.Status)
		assert.Equal(t, models.SpendResolveBackInBand, a.ResolveReason)
		require.NotNil(t, a.ResolvedAt)
		rows := outbox(t, db)
		require.Equal(t, []string{TopicOpened, TopicResolved}, topics(rows))
		ev := decode(t, rows[1])
		assert.Equal(t, ResolveBackInBand, ev.ResolveReason)
		assert.Equal(t, StatusResolved, ev.Status)
	})
}

// .126: a held in-band hour (its day is over its daily band) counts but does
// not resolve; the first in-band hour that is not held resolves.
func TestApplyHeldInBandDoesNotResolve_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		require.NoError(t, s.Apply(ctx, hourly(t0, []Candidate{breach(app7, TypeHourly, hourWindow(t0), 10000)})))
		for i := 1; i <= 4; i++ {
			h := t0.Add(time.Duration(i) * time.Hour)
			ib := inBand(app7, hourWindow(h))
			ib.Held = true
			require.NoError(t, s.Apply(ctx, hourly(h, nil, ib)))
		}
		a := anomalies(t, db)[0]
		assert.Equal(t, models.SpendAnomalyStatusOpen, a.Status)
		assert.Equal(t, 4, a.InBandCount)

		h := t0.Add(5 * time.Hour)
		require.NoError(t, s.Apply(ctx, hourly(h, nil, inBand(app7, hourWindow(h)))))
		a = anomalies(t, db)[0]
		assert.Equal(t, models.SpendAnomalyStatusResolved, a.Status)
		assert.Equal(t, models.SpendResolveBackInBand, a.ResolveReason)
		assert.Equal(t, []string{TopicOpened, TopicResolved}, topics(outbox(t, db)))
	})
}

// One run's in-band windows are matched to open anomalies by scope and
// currency, and a window after the one that resolved the anomaly does
// nothing more.
func TestApplyInBandBatchByScopeAndCurrency_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		require.NoError(t, s.Apply(ctx, hourly(t0, []Candidate{breach(app7, TypeHourly, hourWindow(t0), 10000)})))

		other := Scope{Type: ScopeApp, ID: 8, Name: "Other"}
		eur := inBand(app7, hourWindow(t0.Add(time.Hour)))
		eur.Currency = "EUR"
		var ib []InBand
		for i := 1; i <= 4; i++ {
			ib = append(ib, inBand(app7, hourWindow(t0.Add(time.Duration(i)*time.Hour))))
		}
		run := hourly(t0.Add(4*time.Hour), nil, append([]InBand{eur, inBand(other, hourWindow(t0.Add(time.Hour)))}, ib...)...)
		require.NoError(t, s.Apply(ctx, run))

		all := anomalies(t, db)
		require.Len(t, all, 1)
		assert.Equal(t, models.SpendAnomalyStatusResolved, all[0].Status)
		assert.Equal(t, resolveAfterInBand, all[0].InBandCount, "the fourth window did not count")
		assert.Equal(t, []string{TopicOpened, TopicResolved}, topics(outbox(t, db)))
	})
}

// A breach within 24 h of a resolve reopens the resolved anomaly with
// cost.anomaly.escalated (EC-21); after 24 h it opens a new one.
func TestApplyReopensWithin24h_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, clk := newTestStore(db)
		ctx := context.Background()
		require.NoError(t, s.Apply(ctx, hourly(t0, []Candidate{breach(app7, TypeHourly, hourWindow(t0), 10000)})))
		first := anomalies(t, db)[0]
		_, err := s.Resolve(ctx, first.ID, 1, "fixed the loop")
		require.NoError(t, err)
		resolvedAt := clk.t

		h := t0.Add(23 * time.Hour)
		require.NoError(t, s.Apply(ctx, hourly(h, []Candidate{breach(app7, TypeHourly, hourWindow(h), 5000)})))
		got := anomalies(t, db)
		require.Len(t, got, 1)
		a := got[0]
		assert.Equal(t, models.SpendAnomalyStatusOpen, a.Status)
		assert.Empty(t, a.ResolveReason)
		assert.Nil(t, a.ResolvedAt)
		assert.True(t, a.WindowStart.Equal(h), "the reopened anomaly is about the new window")
		assert.Equal(t, 5000.0, a.LastAlertedExcess)
		assert.Equal(t, []string{TopicOpened, TopicResolved, TopicEscalated}, topics(outbox(t, db)))

		// Resolve again; a breach more than 24 h later opens a new anomaly.
		clk.t = resolvedAt.Add(time.Hour)
		_, err = s.Resolve(ctx, a.ID, 1, "again")
		require.NoError(t, err)
		h = clk.t.Add(25 * time.Hour).Truncate(time.Hour)
		require.NoError(t, s.Apply(ctx, hourly(h, []Candidate{breach(app7, TypeHourly, hourWindow(h), 5000)})))
		got = anomalies(t, db)
		require.Len(t, got, 2)
		assert.Equal(t, models.SpendAnomalyStatusResolved, got[0].Status)
		assert.Equal(t, models.SpendAnomalyStatusOpen, got[1].Status)
		assert.Equal(t, TopicOpened, outbox(t, db)[4].Topic)
	})
}

// An early signal confirmed by its completed day becomes the daily anomaly
// without an event (EC-22); a day that ends in band resolves it
// projection_not_met. On-track early signal runs do not count as in band.
func TestApplyEarlySignal_Postgres(t *testing.T) {
	day := dayWindow(t0)
	early := func(at time.Time, cands []Candidate, ib ...InBand) RunResult {
		return RunResult{Kind: RunEarlySignal, At: at, Window: day, Candidates: cands, InBand: ib}
	}
	daily := func(cands []Candidate, ib ...InBand) RunResult {
		return RunResult{Kind: RunDaily, At: day.End.Add(5 * time.Minute), Window: day, Candidates: cands, InBand: ib}
	}
	signal := func() Candidate {
		c := breach(app7, TypeEarlySignal, day, 50000)
		c.Verdict.Projected = 52000
		c.Verdict.Actual = 20000
		return c
	}

	t.Run("confirmed", func(t *testing.T) {
		pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
			s, _ := newTestStore(db)
			ctx := context.Background()
			require.NoError(t, s.Apply(ctx, early(t0, []Candidate{signal()})))
			rows := outbox(t, db)
			require.Equal(t, []string{TopicOpened}, topics(rows))
			ev := decode(t, rows[0])
			assert.True(t, ev.Window.EarlySignal)
			require.NotNil(t, ev.Projected)
			assert.InDelta(t, 5.2, *ev.Projected, 1e-9)
			assert.Empty(t, mustExclusions(t, db), "a day in progress is not excluded")

			// On track later in the day: not in band.
			require.NoError(t, s.Apply(ctx, early(t0.Add(time.Hour), nil, inBand(app7, day))))
			assert.Equal(t, 0, anomalies(t, db)[0].InBandCount)

			require.NoError(t, s.Apply(ctx, daily([]Candidate{breach(app7, TypeDaily, day, 60000)})))
			a := anomalies(t, db)[0]
			assert.Equal(t, models.SpendAnomalyTypeDaily, a.Type)
			assert.Equal(t, 60000.0, a.Excess)
			assert.Equal(t, []string{TopicOpened}, topics(outbox(t, db)), "confirmation raises no event")

			var st models.SpendAnomalyState
			require.NoError(t, db.Take(&st, models.SpendAnomalyStateID).Error)
			assert.True(t, st.DayWatermark.Equal(day.Start))
			assert.True(t, st.LastEarlySignalAt.Equal(t0.Add(time.Hour)))
		})
	})
	t.Run("projection not met", func(t *testing.T) {
		pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
			s, _ := newTestStore(db)
			ctx := context.Background()
			require.NoError(t, s.Apply(ctx, early(t0, []Candidate{signal()})))
			require.NoError(t, s.Apply(ctx, daily(nil, inBand(app7, day))))
			a := anomalies(t, db)[0]
			assert.Equal(t, models.SpendAnomalyStatusResolved, a.Status)
			assert.Equal(t, models.SpendResolveProjectionNotMet, a.ResolveReason)
			assert.Equal(t, []string{TopicOpened, TopicResolved}, topics(outbox(t, db)))
		})
	})
	t.Run("marked expected, signalled again the same day", func(t *testing.T) {
		pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
			s, _ := newTestStore(db)
			ctx := context.Background()
			require.NoError(t, s.Apply(ctx, early(t0, []Candidate{signal()})))
			_, err := s.MarkExpected(ctx, anomalies(t, db)[0].ID, 1, "launch day")
			require.NoError(t, err)
			require.NoError(t, s.Apply(ctx, early(t0.Add(15*time.Minute), []Candidate{signal()})))
			assert.Len(t, anomalies(t, db), 1)
			assert.Equal(t, []string{TopicOpened, TopicStatusChanged}, topics(outbox(t, db)))
		})
	})
}

func mustExclusions(t *testing.T, db *gorm.DB) []models.SpendAnomalyExclusion {
	t.Helper()
	var ex []models.SpendAnomalyExclusion
	require.NoError(t, db.Find(&ex).Error)
	return ex
}

// One anomaly per scope and currency: a breach of another granularity while
// one is open is the same incident and raises nothing; currencies are kept
// apart (EC-7); an unpriced candidate's counts are not scaled.
func TestApplyOneAnomalyPerScopeAndCurrency_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		tokens := breach(app7, TypeHourly, hourWindow(t0), 60000)
		tokens.Metric, tokens.Unpriced = detect.MetricTokens, true
		tokens.Verdict.Floor = 50000
		eur := breach(app7, TypeHourly, hourWindow(t0), 30000)
		eur.Currency = "EUR"
		require.NoError(t, s.Apply(ctx, hourly(t0, []Candidate{tokens, eur})))
		got := anomalies(t, db)
		require.Len(t, got, 2, "one per currency (EC-7)")
		assert.Equal(t, string(detect.MetricTokens), got[0].Metric)
		assert.True(t, got[0].Unpriced)
		for _, row := range outbox(t, db) {
			if row.AnomalyID == got[0].ID {
				assert.InDelta(t, 60000.0, decode(t, row).Excess, 1e-9, "counts are not scaled")
			}
		}

		day := RunResult{Kind: RunDaily, At: t0.Add(36 * time.Hour), Window: dayWindow(t0),
			Candidates: []Candidate{breach(app7, TypeDaily, dayWindow(t0), 900000)}}
		require.NoError(t, s.Apply(ctx, day))
		assert.Len(t, anomalies(t, db), 2)
		assert.Len(t, outbox(t, db), 2)
		assert.Equal(t, string(detect.GranularityHour), anomalies(t, db)[1].Granularity)
	})
}

// A run with two candidates for one scope, currency and window (two metrics)
// is refused before anything is written: the evaluator keeps one.
func TestApplyRefusesDuplicateCandidates_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		tokens := breach(app7, TypeHourly, hourWindow(t0), 60000)
		tokens.Metric = detect.MetricTokens
		requests := breach(app7, TypeHourly, hourWindow(t0), 200)
		requests.Metric = detect.MetricRequests
		other := breach(Scope{Type: ScopeLLM, ID: 2}, TypeHourly, hourWindow(t0), 10000)
		err := s.Apply(context.Background(), hourly(t0, []Candidate{other, tokens, requests}))
		require.ErrorIs(t, err, ErrDuplicateCandidate)
		assert.Contains(t, err.Error(), "app 7 USD hour")
		assert.Empty(t, anomalies(t, db))
		assert.Empty(t, outbox(t, db))
		var st int64
		require.NoError(t, db.Model(&models.SpendAnomalyState{}).Count(&st).Error)
		assert.Zero(t, st, "the watermark did not move")
	})
}

// The anomaly and its outbox event commit or roll back together, and so does
// the watermark.
func TestApplyRollsBackWithTheOutbox_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		boom := errors.New("outbox write failed")
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:fail_outbox", func(tx *gorm.DB) {
			if tx.Statement.Schema != nil && tx.Statement.Schema.Table == "spend_anomaly_outbox" {
				_ = tx.AddError(boom)
			}
		}))
		err := s.Apply(context.Background(), hourly(t0, []Candidate{breach(app7, TypeHourly, hourWindow(t0), 10000)}))
		require.ErrorIs(t, err, boom)
		require.NoError(t, db.Callback().Create().Remove("test:fail_outbox"))

		assert.Empty(t, anomalies(t, db))
		assert.Empty(t, outbox(t, db))
		assert.Empty(t, mustExclusions(t, db))
		var n int64
		require.NoError(t, db.Model(&models.SpendAnomalyState{}).Where("hour_watermark IS NOT NULL").Count(&n).Error)
		assert.Zero(t, n)
		select {
		case <-s.Written():
			t.Fatal("a rolled back transaction must not nudge the publisher")
		default:
		}

		require.NoError(t, s.Apply(context.Background(), hourly(t0, []Candidate{breach(app7, TypeHourly, hourWindow(t0), 10000)})))
		assert.Len(t, anomalies(t, db), 1)
		select {
		case <-s.Written():
		default:
			t.Fatal("a commit with events nudges the publisher")
		}
	})
}

// Two runs applying the same breach at once (a failover) leave one open
// anomaly: the partial unique index rejects the second (EC-29).
func TestApplyConcurrentRunsOpenOneAnomaly_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		errs := pgtest.Concurrently(4, func(i int) error {
			s, _ := newTestStore(db)
			h := t0.Add(time.Duration(i) * time.Hour)
			return s.Apply(ctx, hourly(h, []Candidate{breach(app7, TypeHourly, hourWindow(h), 10000)}))
		})
		var ok int
		for _, err := range errs {
			if err == nil {
				ok++
			}
		}
		assert.GreaterOrEqual(t, ok, 1)
		var open int64
		require.NoError(t, db.Model(&models.SpendAnomaly{}).Where("status IN ?", openStatuses).Count(&open).Error)
		assert.Equal(t, int64(1), open)
		assert.Equal(t, TopicOpened, outbox(t, db)[0].Topic)
		var opened int64
		require.NoError(t, db.Model(&models.SpendAnomalyOutbox{}).Where("topic = ?", TopicOpened).Count(&opened).Error)
		assert.Equal(t, int64(1), opened)
	})
}

// Watermarks only move forward; an unknown run kind is an error.
func TestApplyWatermarks_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		require.NoError(t, s.Apply(ctx, hourly(t0.Add(time.Hour), nil)))
		require.NoError(t, s.Apply(ctx, hourly(t0, nil)))
		var st models.SpendAnomalyState
		require.NoError(t, db.Take(&st, models.SpendAnomalyStateID).Error)
		assert.True(t, st.HourWatermark.Equal(t0.Add(time.Hour)))
		assert.Nil(t, st.DayWatermark)

		require.Error(t, s.Apply(ctx, RunResult{Kind: "weekly", At: t0}))
		// A run without At uses the clock.
		require.NoError(t, s.Apply(ctx, RunResult{Kind: RunEarlySignal}))
		require.NoError(t, db.Take(&st, models.SpendAnomalyStateID).Error)
		assert.True(t, st.LastEarlySignalAt.Equal(t0.Add(65*time.Minute)))
	})
}
