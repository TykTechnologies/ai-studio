package spendanomaly

import (
	"context"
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
	for _, tc := range []struct {
		apps    int
		skipped int
	}{{198, 0}, {199, 1}} {
		pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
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
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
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
