package spendanomaly

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// idleSpikes writes, per App, one record eight days before ev (so the
// scope has history and its 7-day fallback samples are real zeros) and a
// spike of costs[i] (×10000) in hour ev. Every App, the LLM and the org
// are idle scopes breaching on new activity.
func idleSpikes(t *testing.T, db *gorm.DB, apps []uint, llm uint, ev time.Time, costs []float64) {
	t.Helper()
	var recs []models.LLMChatRecord
	for i, a := range apps {
		base := models.LLMChatRecord{AppID: a, LLMID: llm, Name: "hand-model", Vendor: "openai",
			PromptTokens: 100, ResponseTokens: 50, TotalTokens: 150, Currency: "USD", InteractionType: models.ProxyInteraction}
		old, spike := base, base
		old.TimeStamp, old.Cost = ev.Add(-8*day), 1
		spike.TimeStamp, spike.Cost = ev.Add(10*time.Minute), costs[i]
		recs = append(recs, old, spike)
	}
	insertRecords(t, db, recs)
}

// hourlyRun is the evaluator's hourly run of ev.
func hourlyRun(t *testing.T, lc *recordingLifecycle, ev time.Time) RunResult {
	t.Helper()
	for _, r := range lc.runs {
		if r.Kind == RunHourly && r.Window.Start.Equal(ev) {
			return r
		}
	}
	t.Fatalf("no hourly run for %s", ev)
	return RunResult{}
}

// .54: candidates up to the contributor cap (200) all get contributors;
// the 201st, the App with the smallest excess, is recorded with an empty
// list, counted on the run result. The LLM and org parents always get
// theirs, so 198 or 199 Apps make 200 or 201 candidates.
func TestContributorCapBoundary_Postgres(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		apps    int
		skipped int
	}{{198, 0}, {199, 1}} {
		forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
			apps, llm := handFixtures(t, db, tc.apps)
			ev := handEvent()
			costs := make([]float64, len(apps))
			for i := range costs {
				costs[i] = 30000 + float64(len(apps)-i)*100 // the last App has the smallest excess
			}
			idleSpikes(t, db, apps, llm, ev, costs)
			e, lc := handEvaluator(db)
			_, err := e.RunAt(context.Background(), ev.Add(time.Hour+EvalGrace))
			require.NoError(t, err)

			run := hourlyRun(t, lc, ev)
			require.Len(t, run.Candidates, DefaultMaxContributors+tc.skipped)
			assert.Equal(t, tc.skipped, run.ContributorsSkipped)
			last := apps[len(apps)-1]
			for _, c := range run.Candidates {
				if tc.skipped == 1 && c.Scope.Type == ScopeApp && c.Scope.ID == last {
					assert.NotNil(t, c.Contributors, "past the cap: an empty list, not nil")
					assert.Empty(t, c.Contributors)
					continue
				}
				assert.NotEmpty(t, c.Contributors, "%s %d", c.Scope.Type, c.Scope.ID)
			}
		})
	}
}

// .54: grouping does not depend on the cap. With room for no App, the LLM
// and org parents still get their breakdown, and the App carrying most of
// their excess takes them as related scopes (EC-15).
func TestGroupingPastTheContributorCap_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		apps, llm := handFixtures(t, db, 3)
		ev := handEvent()
		idleSpikes(t, db, apps, llm, ev, []float64{500000, 30000, 30000})
		r := NewRoller(db)
		r.isLeader = func() bool { return true }
		lc := &recordingLifecycle{db: db}
		e := NewEvaluator(EvaluatorConfig{DB: db, Lifecycle: lc, Roller: r, MaxContributors: 2})
		_, err := e.RunAt(context.Background(), ev.Add(time.Hour+EvalGrace))
		require.NoError(t, err)

		run := hourlyRun(t, lc, ev)
		assert.Equal(t, 3, run.ContributorsSkipped)
		require.Len(t, run.Candidates, 3, "the LLM and org are suppressed: %+v", run.Candidates)
		for _, c := range run.Candidates {
			require.Equal(t, ScopeApp, c.Scope.Type)
			assert.Empty(t, c.Contributors)
			if c.Scope.ID == apps[0] {
				assert.ElementsMatch(t, []string{string(ScopeLLM), string(ScopeOrg)}, relatedTypes(c))
			} else {
				assert.Empty(t, c.RelatedScopes)
			}
		}
	})
}

// .55, EC-15 with the real lifecycle: an App anomaly opened in run 1 takes
// the LLM and org it explains; in run 2 the App is muted, so it is no
// candidate, but its open anomaly still explains a second LLM, which is
// suppressed and added to the anomaly's related scopes.
func TestParentRelatedToAnOpenAppAnomaly_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		apps, llm1 := handFixtures(t, db, 1)
		llm2 := models.LLM{Name: "hand-llm-2", Vendor: "openai"}
		require.NoError(t, db.Create(&llm2).Error)
		app, ev := apps[0], handEvent()
		rec := func(llm uint, at time.Time, cost float64) models.LLMChatRecord {
			return models.LLMChatRecord{TimeStamp: at, AppID: app, LLMID: llm, Name: "hand-model", Vendor: "openai",
				PromptTokens: 100, ResponseTokens: 50, TotalTokens: 150, Cost: cost, Currency: "USD", InteractionType: models.ProxyInteraction}
		}
		insertRecords(t, db, []models.LLMChatRecord{
			rec(llm1, ev.Add(-8*day), 1), rec(llm2.ID, ev.Add(-8*day), 1),
			rec(llm1, ev.Add(10*time.Minute), 500000),
			rec(llm2.ID, ev.Add(130*time.Minute), 500000),
		})
		r := NewRoller(db)
		r.isLeader = func() bool { return true }
		mutes := &mutesFake{}
		e := NewEvaluator(EvaluatorConfig{DB: db, Lifecycle: NewStore(db), Roller: r, Mutes: mutes})
		ctx := context.Background()

		res, err := e.RunAt(ctx, ev.Add(time.Hour+EvalGrace))
		require.NoError(t, err)
		run1 := res[0]
		require.Equal(t, RunHourly, run1.Kind)
		require.Len(t, run1.Candidates, 1, "%+v", run1.Candidates)
		assert.Len(t, run1.Related, 2)

		// Run 2 evaluates hour ev+2h, when only the second LLM is used.
		mutes.mutes = []models.SpendAnomalyMute{{ScopeType: string(ScopeApp), ScopeID: app,
			StartsAt: ev.Add(2 * time.Hour), EndsAt: ev.Add(3 * time.Hour)}}
		res, err = e.RunAt(ctx, ev.Add(3*time.Hour+EvalGrace))
		require.NoError(t, err)
		var run2 RunResult
		for _, r := range res {
			assert.Empty(t, r.Candidates, "%s: the LLM and org are explained by the open App anomaly", r.Kind)
			if r.Kind == RunHourly && r.Window.Start.Equal(ev.Add(2*time.Hour)) {
				run2 = r
			}
		}
		assert.ElementsMatch(t, []Relation{
			{Scope: Key{Type: ScopeApp, ID: app}, Currency: "USD", Related: RelatedScope{Type: string(ScopeLLM), ID: llm2.ID, Name: llm2.Name}},
			{Scope: Key{Type: ScopeApp, ID: app}, Currency: "USD", Related: RelatedScope{Type: string(ScopeOrg), Name: OrgName}},
		}, run2.Related)

		var rows []models.SpendAnomaly
		require.NoError(t, db.Find(&rows).Error)
		require.Len(t, rows, 1)
		var related []string
		for _, s := range rows[0].RelatedScopes {
			related = append(related, s.Type+"/"+strconv.FormatUint(uint64(s.ID), 10))
		}
		assert.ElementsMatch(t, []string{
			"llm/" + strconv.FormatUint(uint64(llm1), 10), "org/0", "llm/" + strconv.FormatUint(uint64(llm2.ID), 10),
		}, related)
	})
}
