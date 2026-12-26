package spendanomaly

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/trafficgen"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// hand is hand-built traffic for the edge cases trafficgen has no scenario
// for: per hour, requests of a fixed cost on one App (0 is Studio Chat) and
// LLM.
type hand struct {
	app, llm    uint
	team        *uint
	perHour     int
	costPerReq  float64 // ×10000
	agent       string
	interaction models.InteractionType
}

// emit writes the stream's records for every hour in [from, to), scaled by
// mult(hour) requests.
func (h hand) emit(from, to time.Time, mult func(time.Time) float64) []models.LLMChatRecord {
	var out []models.LLMChatRecord
	for t := from; t.Before(to); t = t.Add(time.Hour) {
		n := int(float64(h.perHour) * mult(t))
		for i := 0; i < n; i++ {
			it := h.interaction
			if it == "" {
				it = models.ProxyInteraction
			}
			out = append(out, models.LLMChatRecord{
				TimeStamp: t.Add(time.Duration(i) * time.Hour / time.Duration(n+1)), AppID: h.app, LLMID: h.llm, TeamID: h.team,
				Name: "hand-model", Vendor: "openai", PromptTokens: 100, ResponseTokens: 50, TotalTokens: 150,
				Cost: h.costPerReq, Currency: "USD", ActingAgent: h.agent, InteractionType: it,
			})
		}
	}
	return out
}

func flat(time.Time) float64 { return 1 }

// handFixtures creates n Apps and one LLM and returns their IDs.
func handFixtures(t *testing.T, db *gorm.DB, apps int) ([]uint, uint) {
	t.Helper()
	llm := models.LLM{Name: "hand-llm", Vendor: "openai"}
	require.NoError(t, db.Create(&llm).Error)
	var ids []uint
	for i := 0; i < apps; i++ {
		cred, err := models.NewCredential()
		require.NoError(t, err)
		require.NoError(t, cred.Create(db))
		a := models.App{Name: "hand-app-" + string(rune('a'+i)), IsActive: true, CredentialID: cred.ID}
		require.NoError(t, db.Create(&a).Error)
		ids = append(ids, a.ID)
	}
	return ids, llm.ID
}

func handEvaluator(db *gorm.DB) (*Evaluator, *recordingLifecycle) {
	r := NewRoller(db)
	r.isLeader = func() bool { return true }
	lc := &recordingLifecycle{db: db}
	return NewEvaluator(EvaluatorConfig{DB: db, Lifecycle: lc, Roller: r}), lc
}

// event is a fixed hour three days ago (history ends there).
func handEvent() time.Time { return time.Now().UTC().Truncate(day).Add(-3*day + 12*time.Hour) }

// EC-16: an LLM spike spread over many Apps, none anomalous alone, is an
// LLM anomaly with Apps as contributors.
func TestLLMSpreadOverAppsStaysOnTheLLM_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		apps, llm := handFixtures(t, db, 10)
		ev := handEvent()
		var recs []models.LLMChatRecord
		for _, a := range apps {
			// $0.30 an hour each; 3x in the event hour: $0.60 excess, under
			// the $1 floor. The LLM's $6 excess clears it.
			s := hand{app: a, llm: llm, perHour: 3, costPerReq: 1000}
			recs = append(recs, s.emit(ev.Add(-28*day), ev.Add(time.Hour), func(h time.Time) float64 {
				if h.Equal(ev) {
					return 3
				}
				return 1
			})...)
		}
		insertRecords(t, db, recs)
		e, lc := handEvaluator(db)
		_, err := e.RunAt(context.Background(), ev.Add(time.Hour+EvalGrace))
		require.NoError(t, err)
		hourly := ofType(lc.candidates(), TypeHourly)
		var llmCand *Candidate
		for i, c := range hourly {
			assert.NotEqual(t, ScopeApp, c.Scope.Type, "no App is anomalous alone")
			if c.Scope.Type == ScopeLLM {
				llmCand = &hourly[i]
			}
		}
		require.NotNil(t, llmCand, "%+v", hourly)
		require.Len(t, llmCand.Contributors, 3)
		for _, c := range llmCand.Contributors {
			assert.Equal(t, DimApp, c.Dimension, "the top Apps, ahead of the one model: %+v", llmCand.Contributors)
		}
	})
}

// The largest project and agent type follow the top 3, which stay as they are.
// An App's own anomaly names no project; a type the catalog does not have, and
// the gateway's own calls, add no agent type.
func TestProjectAndAgentTypeContributors_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		apps, llm := handFixtures(t, db, 7)
		require.NoError(t, db.Where("1 = 1").Delete(&models.CatalogAgentType{}).Error)
		for id, name := range map[string]string{"codex": "Codex", "acme_bot": "Acme Bot"} {
			require.NoError(t, db.Create(&models.CatalogAgentType{ID: id, Name: name}).Error)
		}
		big, small := models.Project{Name: "Apollo", BudgetCode: "A1"}, models.Project{Name: "Zeus", BudgetCode: "Z1"}
		require.NoError(t, db.Create(&big).Error)
		require.NoError(t, db.Create(&small).Error)
		ev := handEvent()
		var recs []models.LLMChatRecord
		for i, app := range apps {
			project, agent, source, interaction, spike := &big.ID, "acme-bot", "declared", models.ProxyInteraction, 9.0
			switch i {
			case 1:
				agent = "acme_bot" // the same type in the catalog's spelling
			case 2, 3:
				project, agent, source = &small.ID, "codex", "detected"
			case 4:
				project, agent, spike = nil, "nobody_knows", 30
			case 5:
				project, agent, source, interaction, spike = nil, "codex", "detected", models.GuardrailJudgeInteraction, 30
			case 6:
				project, agent, source, interaction, spike = nil, "codex", "detected", models.ContextClassifierInteraction, 30
			}
			if i == 0 {
				spike = 20
			}
			s := hand{app: app, llm: llm, perHour: 3, costPerReq: 5000, interaction: interaction}
			for _, r := range s.emit(ev.Add(-28*day), ev.Add(time.Hour), func(h time.Time) float64 {
				if h.Equal(ev) {
					return spike
				}
				return 1
			}) {
				r.ProjectID, r.AgentTypeID, r.AgentTypeSource = project, agent, source
				recs = append(recs, r)
			}
		}
		insertRecords(t, db, recs)
		e, lc := handEvaluator(db)
		_, err := e.RunAt(context.Background(), ev.Add(time.Hour+EvalGrace))
		require.NoError(t, err)
		seen := map[ScopeType]bool{}
		for _, c := range ofType(lc.candidates(), TypeHourly) {
			if seen[c.Scope.Type] = true; c.Scope.Type == ScopeApp {
				for _, x := range c.Contributors {
					assert.NotEqual(t, DimProject, x.Dimension, "an App has one project")
				}
				if c.Scope.ID == apps[0] {
					last := c.Contributors[len(c.Contributors)-1]
					assert.Equal(t, []string{DimAgentType, "acme_bot", "Acme Bot"}, []string{last.Dimension, last.ID, last.Value})
				}
				if slices.Contains(apps[4:], c.Scope.ID) {
					assert.Len(t, c.Contributors, 3)
				}
				continue
			}
			require.Len(t, c.Contributors, 5, "%s: %+v", c.Scope.Type, c.Contributors)
			for _, x := range c.Contributors[:3] {
				assert.NotContains(t, []string{DimProject, DimAgentType}, x.Dimension)
				assert.Empty(t, x.ID)
			}
			perReq := 5000.0 * 3
			assert.Equal(t, []Contributor{
				{Dimension: DimProject, Value: "Apollo", ID: strconv.FormatUint(uint64(big.ID), 10), Expected: 2 * perReq, Actual: 29 * perReq},
				{Dimension: DimAgentType, Value: "Acme Bot", ID: "acme_bot", Expected: 2 * perReq, Actual: 29 * perReq},
			}, c.Contributors[3:])
		}
		assert.True(t, seen[ScopeApp])
		assert.True(t, seen[ScopeLLM] || seen[ScopeOrg], "%v", seen)
	})
}

// EC-17, AC3: Studio Chat traffic counts towards the LLM and org and shows
// as the contributor "Studio Chat"; an acting agent shows as a contributor.
func TestStudioChatAndActingAgentContributors_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		_, llm := handFixtures(t, db, 0)
		ev := handEvent()
		s := hand{app: 0, llm: llm, perHour: 10, costPerReq: 5000, agent: "looping-agent", interaction: models.ChatInteraction}
		insertRecords(t, db, s.emit(ev.Add(-28*day), ev.Add(time.Hour), func(h time.Time) float64 {
			if h.Equal(ev) {
				return 8
			}
			return 1
		}))
		e, lc := handEvaluator(db)
		_, err := e.RunAt(context.Background(), ev.Add(time.Hour+EvalGrace))
		require.NoError(t, err)
		hourly := ofType(lc.candidates(), TypeHourly)
		require.NotEmpty(t, hourly)
		for _, c := range hourly {
			assert.NotEqual(t, ScopeApp, c.Scope.Type, "app 0 is no App scope")
			assert.Equal(t, detect.DriverVolume, c.Verdict.Driver)
			values := map[string]string{}
			for _, x := range c.Contributors {
				values[x.Dimension] = x.Value
			}
			assert.Equal(t, "looping-agent", values[DimActingAgent], "%+v", c.Contributors)
			// Every dimension has one value carrying the whole excess; ties
			// go by dimension name, so App is among the top 3.
			assert.Equal(t, StudioChatName, values[DimApp], "%+v", c.Contributors)
		}
	})
}

// A contributor of dimension on_behalf_of says how the user was established,
// from the calls of the window alone: not verified as soon as one call was not
// (TAS-119). The other dimensions say nothing.
func TestOnBehalfOfContributorVerification_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		_, llm := handFixtures(t, db, 0)
		ev := handEvent()
		s := hand{app: 0, llm: llm, perHour: 10, costPerReq: 5000, interaction: models.ChatInteraction}
		recs := s.emit(ev.Add(-28*day), ev.Add(time.Hour), func(h time.Time) float64 {
			if h.Equal(ev) {
				return 8
			}
			return 1
		})
		for i := range recs {
			inWindow := !recs[i].TimeStamp.Before(ev)
			switch i % 2 {
			case 0: // verified, but for one call in the window
				recs[i].OnBehalfOf, recs[i].SubjectVerification = "mixed", "verified"
				if inWindow && i%10 == 0 {
					recs[i].SubjectVerification = "asserted"
				}
			default: // not verified before, verified in the window
				recs[i].OnBehalfOf, recs[i].SubjectVerification = "verified", "declared"
				if inWindow {
					recs[i].SubjectVerification = "verified"
				}
			}
		}
		insertRecords(t, db, recs)
		e, lc := handEvaluator(db)
		_, err := e.RunAt(context.Background(), ev.Add(time.Hour+EvalGrace))
		require.NoError(t, err)
		hourly := ofType(lc.candidates(), TypeHourly)
		require.NotEmpty(t, hourly)
		for _, c := range hourly {
			got := map[string]string{}
			for _, x := range c.Contributors {
				if x.Dimension == DimOnBehalfOf {
					got[x.Value] = x.Verification
				} else {
					assert.Empty(t, x.Verification, x.Dimension)
				}
			}
			assert.Equal(t, map[string]string{"mixed": "asserted", "verified": "verified"}, got, "%+v", c.Contributors)
		}
	})
}

func TestAddVerification(t *testing.T) {
	for _, tc := range []struct {
		said []string
		want string
	}{
		{nil, ""},
		{[]string{""}, ""},
		{[]string{"verified", "verified"}, "verified"},
		{[]string{"", "verified"}, ""},
		{[]string{"", "verified", "none"}, "none"},
		{[]string{"verified", "none"}, "none"},
		{[]string{"none", "asserted", "verified"}, "asserted"},
		{[]string{"asserted", "declared", "none"}, "declared"},
		{[]string{"verified", "later"}, "later"},
		{[]string{"later", "none"}, "later"},
	} {
		for range 2 { // in either order
			b := &breakdown{verification: map[string]string{}}
			for _, v := range tc.said {
				b.addVerification("jane", v)
			}
			assert.Equal(t, tc.want, b.verification["jane"], "%v", tc.said)
			slices.Reverse(tc.said)
		}
	}
}

// EC-12: a weekly burst in the same hour of week is absorbed by the
// hour-of-week baseline; EC-14: a sharp fall raises nothing.
func TestWeeklyBurstAndFallRaiseNothing_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		apps, llm := handFixtures(t, db, 2)
		ev := handEvent()
		burst := hand{app: apps[0], llm: llm, perHour: 10, costPerReq: 5000}
		fall := hand{app: apps[1], llm: llm, perHour: 10, costPerReq: 5000}
		recs := burst.emit(ev.Add(-28*day), ev.Add(time.Hour), func(h time.Time) float64 {
			if ev.Sub(h)%(7*day) == 0 {
				return 10 // every week at this hour
			}
			return 1
		})
		recs = append(recs, fall.emit(ev.Add(-28*day), ev, flat)...) // nothing in the event hour
		insertRecords(t, db, recs)
		e, lc := handEvaluator(db)
		_, err := e.RunAt(context.Background(), ev.Add(time.Hour+EvalGrace))
		require.NoError(t, err)
		for _, c := range ofType(lc.candidates(), TypeHourly) {
			assert.False(t, c.Scope.Type == ScopeApp, "%+v", c)
		}
	})
}

// EC-10, EC-32: under 14 days of history the 7-day fallback is used, with
// low confidence.
func TestShortHistoryUsesTheFallbackWithLowConfidence_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ds, err := trafficgen.Generate("spike", trafficgen.Options{Seed: 1, Days: 10,
			Start: time.Now().UTC().Truncate(day).Add(-13 * day)})
		require.NoError(t, err)
		_, err = trafficgen.WriteDB(context.Background(), db, ds, 0)
		require.NoError(t, err)
		e, lc := handEvaluator(db)
		for _, at := range ds.EvaluateAt {
			_, err := e.RunAt(context.Background(), at)
			require.NoError(t, err)
		}
		cs := ofType(lc.candidates(), TypeHourly)
		require.Len(t, cs, 1, "%+v", cs)
		assert.Equal(t, detect.ConfidenceLow, cs[0].Verdict.Confidence)
	})
}

// EC-5: failed and zero-token requests count towards requests and add no
// cost.
func TestFailedRequestsCountAsRequestsOnly_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		apps, llm := handFixtures(t, db, 1)
		ev := handEvent()
		ok := hand{app: apps[0], llm: llm, perHour: 2, costPerReq: 5000}
		failed := ok.emit(ev, ev.Add(time.Hour), flat)
		for i := range failed {
			failed[i].PromptTokens, failed[i].ResponseTokens, failed[i].TotalTokens, failed[i].Cost = 0, 0, 0, 0
		}
		insertRecords(t, db, append(ok.emit(ev, ev.Add(time.Hour), flat), failed...))
		r := NewRoller(db)
		r.isLeader = func() bool { return true }
		require.NoError(t, r.CatchUp(context.Background()))
		b, err := loadBuckets(context.Background(), db, []time.Time{ev}, time.Hour)
		require.NoError(t, err)
		u := b.get(series{Scope: Key{Type: ScopeApp, ID: apps[0]}, Currency: "USD"}, ev)
		assert.Equal(t, 4.0, u.Requests)
		assert.Equal(t, 2*5000.0, u.Cost)
		assert.Equal(t, 2*150.0, u.Tokens)
	})
}

// EC-19 (documented, not corrected): records keep the team they were
// stamped with, so an App's history stays with its old Team.
func TestHistoryStaysWithTheOldTeam_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		apps, llm := handFixtures(t, db, 1)
		ev := handEvent()
		oldTeam, newTeam := uint(41), uint(42)
		before := hand{app: apps[0], llm: llm, team: &oldTeam, perHour: 2, costPerReq: 5000}
		after := before
		after.team = &newTeam
		insertRecords(t, db, append(before.emit(ev.Add(-2*day), ev, flat), after.emit(ev, ev.Add(time.Hour), flat)...))
		r := NewRoller(db)
		r.isLeader = func() bool { return true }
		require.NoError(t, r.CatchUp(context.Background()))
		first, err := loadFirstSeen(context.Background(), db)
		require.NoError(t, err)
		assert.True(t, first[series{Scope: Key{Type: ScopeTeam, ID: oldTeam}, Currency: "USD"}].Equal(ev.Add(-2*day)))
		assert.True(t, first[series{Scope: Key{Type: ScopeTeam, ID: newTeam}, Currency: "USD"}].Equal(ev), "the new Team starts fresh")
	})
}

// EC-37: with no org spend the floors are the $1/h and $5/day minimums.
func TestFloorsOfAnEmptyOrgAreTheMinimums(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	f := NewFloorProvider(db, nil)
	all, err := f.Refresh(context.Background(), time.Now())
	require.NoError(t, err)
	assert.Empty(t, all)
	fl, err := f.Floors(context.Background(), "usd")
	require.NoError(t, err)
	assert.Equal(t, detect.Floors{Hourly: 1 * detect.CostScale, Daily: 5 * detect.CostScale, Source: detect.FloorSourceScaled}, fl)
}

// AC13, EC-13: anomalous windows of the same granularity, expected windows
// and muted windows are left out of a baseline (detect applies the 8-day
// limit).
func TestBaselineExclusions(t *testing.T) {
	k := Key{Type: ScopeApp, ID: 7}
	h := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	rc := &runContext{mutes: []models.SpendAnomalyMute{{ScopeType: "app", ScopeID: 7, StartsAt: h.Add(-7*day + 10*time.Minute), EndsAt: h.Add(-7*day + 20*time.Minute)}}}
	x := exclusions{k: {
		{ScopeType: "app", ScopeID: 7, Granularity: "hour", WindowStart: h.Add(-14 * day), Reason: models.SpendExclusionAnomalous},
		{ScopeType: "app", ScopeID: 7, Granularity: "day", WindowStart: h.Add(-21 * day).Truncate(day), Reason: models.SpendExclusionExpected},
		{ScopeType: "app", ScopeID: 7, Granularity: "day", WindowStart: h.Add(-28 * day).Truncate(day), Reason: models.SpendExclusionAnomalous},
	}}
	g := detect.GranularityHour
	assert.True(t, rc.excluded(x, k, g, h.Add(-7*day), time.Hour), "muted for part of the hour")
	assert.True(t, rc.excluded(x, k, g, h.Add(-14*day), time.Hour), "anomalous hour")
	assert.True(t, rc.excluded(x, k, g, h.Add(-21*day), time.Hour), "inside an expected day")
	assert.False(t, rc.excluded(x, k, g, h.Add(-28*day), time.Hour), "an anomalous day does not exclude its hours")
	assert.False(t, rc.excluded(x, Key{Type: ScopeApp, ID: 8}, g, h.Add(-14*day), time.Hour), "other scope")
	cancelled := h.Add(-7*day + 5*time.Minute)
	rc.mutes[0].CancelledAt = &cancelled
	assert.False(t, rc.excluded(x, k, g, h.Add(-7*day), time.Hour), "a mute cancelled before it started")
}

// Contract (.33): an unpriced scope breaching on tokens and requests reports
// one candidate on tokens.
func TestOneCandidatePerWindowByMetricPrecedence(t *testing.T) {
	e := NewEvaluator(EvaluatorConfig{})
	rc := &runContext{sensitivity: detect.SensitivityMedium, names: scopeNames{apps: map[uint]named{1: {Name: "a"}}}}
	s := series{Scope: Key{Type: ScopeApp, ID: 1}, Currency: "USD"}
	win := Window{Granularity: detect.GranularityHour, Start: time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)}
	win.End = win.Start.Add(time.Hour)
	base := []usage{{Tokens: 10_000, Requests: 10}, {Tokens: 11_000, Requests: 11}, {Tokens: 9_000, Requests: 9}}
	c, inBand, err := e.judge(rc, s, RunHourly, win, usage{Tokens: 500_000, Requests: 500}, base, detect.ConfidenceNormal)
	require.NoError(t, err)
	require.NotNil(t, c)
	assert.Equal(t, detect.MetricTokens, c.Metric)
	assert.True(t, c.Unpriced)
	assert.Empty(t, inBand)
}

// .77: a series with a negative amount in its window (App 1) or in a
// baseline hour (App 2) is skipped; the run goes on and judges the others
// (App 0 raises, App 3 stays in band), so one bad row does not stop
// detection for every scope.
func TestNegativeSeriesIsSkipped_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		apps, llm := handFixtures(t, db, 4)
		ev := handEvent()
		idleSpikes(t, db, apps[:3], llm, ev, []float64{500000, 500000, 500000})
		rec := func(app uint, at time.Time, cost float64) models.LLMChatRecord {
			return models.LLMChatRecord{TimeStamp: at, AppID: app, LLMID: llm, Name: "hand-model", Vendor: "openai",
				PromptTokens: 100, ResponseTokens: 50, TotalTokens: 150, Cost: cost, Currency: "USD", InteractionType: models.ProxyInteraction}
		}
		insertRecords(t, db, []models.LLMChatRecord{
			rec(apps[1], ev.Add(20*time.Minute), -900000),
			rec(apps[2], ev.Add(-day+5*time.Minute), -10),
			rec(apps[3], ev.Add(-8*day), 1), rec(apps[3], ev.Add(5*time.Minute), 1),
		})
		e, lc := handEvaluator(db)
		res, err := e.RunAt(context.Background(), ev.Add(time.Hour+EvalGrace))
		require.NoError(t, err)
		require.NotEmpty(t, res)
		run := hourlyRun(t, lc, ev)
		var raised []uint
		for _, c := range run.Candidates {
			if c.Scope.Type == ScopeApp {
				raised = append(raised, c.Scope.ID)
			}
		}
		assert.Equal(t, []uint{apps[0]}, raised)
		var inBand []uint
		for _, ib := range run.InBand {
			if ib.Scope.Type == ScopeApp {
				inBand = append(inBand, ib.Scope.ID)
			}
		}
		assert.NotContains(t, inBand, apps[1])
		assert.NotContains(t, inBand, apps[2])
		assert.Contains(t, inBand, apps[3])
		for _, r := range lc.runs {
			for _, c := range r.Candidates {
				assert.False(t, c.Scope.Type == ScopeApp && (c.Scope.ID == apps[1] || c.Scope.ID == apps[2]), "%s raised a skipped series", r.Kind)
			}
		}
	})
}
