package spendanomaly

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A parent explained by an App with an open anomaly is added to that
// anomaly's related scopes once, with no event (EC-15).
func TestApplyRelated_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		openOne(t, s, db)
		team := RelatedScope{Type: "team", ID: 3, Name: "Support"}
		llm := RelatedScope{Type: "llm", ID: 9, Name: "gpt"}
		next := t0.Add(time.Hour)

		run := hourly(next, nil)
		run.Related = []Relation{
			{Scope: app7.Key(), Currency: "USD", Related: team},
			{Scope: app7.Key(), Currency: "USD", Related: team},
			{Scope: app7.Key(), Currency: "EUR", Related: llm},                 // no EUR anomaly
			{Scope: Key{Type: ScopeApp, ID: 8}, Currency: "USD", Related: llm}, // no anomaly
		}
		require.NoError(t, s.Apply(ctx, run))
		got := anomalies(t, db)
		require.Len(t, got, 1)
		assert.Equal(t, []RelatedScope{team}, got[0].RelatedScopes)

		run = hourly(next.Add(time.Hour), nil)
		run.Related = []Relation{{Scope: app7.Key(), Currency: "USD", Related: team}}
		require.NoError(t, s.Apply(ctx, run))
		assert.Equal(t, []RelatedScope{team}, anomalies(t, db)[0].RelatedScopes, "a repeat adds nothing")
		assert.Equal(t, []string{TopicOpened}, topics(outbox(t, db)), "no event")

		// A later breach carrying another parent keeps the earlier one.
		c := breach(app7, TypeHourly, hourWindow(next.Add(2*time.Hour)), 10000)
		c.RelatedScopes = []RelatedScope{llm, team}
		require.NoError(t, s.Apply(ctx, hourly(next.Add(2*time.Hour), []Candidate{c})))
		assert.Equal(t, []RelatedScope{team, llm}, anomalies(t, db)[0].RelatedScopes)
	})
}

// A relation finds an App anomaly opened by the same run.
func TestApplyRelatedToAnomalyOpenedInRun_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		team := RelatedScope{Type: "team", ID: 3, Name: "Support"}
		run := hourly(t0, []Candidate{breach(app7, TypeHourly, hourWindow(t0), 10000)})
		run.Related = []Relation{{Scope: app7.Key(), Currency: "USD", Related: team}}
		require.NoError(t, s.Apply(context.Background(), run))
		assert.Equal(t, []RelatedScope{team}, anomalies(t, db)[0].RelatedScopes)
	})
}

// A relation is added whatever the open anomaly's granularity: a daily run
// relates a parent to the App's open hourly anomaly.
func TestApplyRelatedOtherGranularity_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		openOne(t, s, db)
		team := RelatedScope{Type: "team", ID: 3, Name: "Support"}
		day := dayWindow(t0)
		c := breach(app7, TypeDaily, day, 30000)
		run := RunResult{Kind: RunDaily, At: day.End.Add(5 * time.Minute), Window: day, Candidates: []Candidate{c},
			Related: []Relation{{Scope: app7.Key(), Currency: "USD", Related: team}}}
		require.NoError(t, s.Apply(context.Background(), run))
		got := anomalies(t, db)
		require.Len(t, got, 1)
		assert.Equal(t, string(TypeHourly), got[0].Type)
		assert.Equal(t, []RelatedScope{team}, got[0].RelatedScopes)
	})
}

// An empty contributors list (a mass event past the cap) is "not computed":
// it is stored on a new anomaly but never replaces stored contributors.
func TestEmptyContributorsKeepStored_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		c := breach(app7, TypeHourly, hourWindow(t0), 10000)
		c.Contributors = []Contributor{}
		require.NoError(t, s.Apply(ctx, hourly(t0, []Candidate{c})))
		got := anomalies(t, db)[0].Contributors
		assert.NotNil(t, got, "stored as not computed")
		assert.Empty(t, got)

		top := []Contributor{{Dimension: "user", Value: "dev", Expected: 100, Actual: 9100}}
		next := t0.Add(time.Hour)
		c = breach(app7, TypeHourly, hourWindow(next), 10000)
		c.Contributors = top
		require.NoError(t, s.Apply(ctx, hourly(next, []Candidate{c})))
		assert.Equal(t, top, anomalies(t, db)[0].Contributors)

		for i, cs := range [][]Contributor{{}, nil} {
			at := next.Add(time.Duration(i+1) * time.Hour)
			c = breach(app7, TypeHourly, hourWindow(at), 10000)
			c.Contributors = cs
			require.NoError(t, s.Apply(ctx, hourly(at, []Candidate{c})))
			assert.Equal(t, top, anomalies(t, db)[0].Contributors)
		}
	})
}

// A reopen for a new window takes the new candidate's contributors (an
// empty list too) and related scopes: nothing of the resolved window's is
// carried (EC-21).
func TestReopenTakesNewWindowContributorsAndRelated_Postgres(t *testing.T) {
	for _, tc := range []struct {
		name string
		next []Contributor
	}{
		{"empty list", []Contributor{}},
		{"new list", []Contributor{{Dimension: "model", Value: "gpt-5", Expected: 10, Actual: 900}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
				s, _ := newTestStore(db)
				ctx := context.Background()
				old := breach(app7, TypeHourly, hourWindow(t0), 10000)
				old.Contributors = []Contributor{{Dimension: "user", Value: "dev", Expected: 100, Actual: 9100}}
				old.RelatedScopes = []RelatedScope{{Type: "team", ID: 3, Name: "Support"}}
				require.NoError(t, s.Apply(ctx, hourly(t0, []Candidate{old})))
				_, err := s.Resolve(ctx, anomalies(t, db)[0].ID, 1, "fixed")
				require.NoError(t, err)

				h := t0.Add(5 * time.Hour)
				c := breach(app7, TypeHourly, hourWindow(h), 10000)
				c.Contributors = tc.next
				llm := RelatedScope{Type: "llm", ID: 9, Name: "gpt"}
				c.RelatedScopes = []RelatedScope{llm}
				require.NoError(t, s.Apply(ctx, hourly(h, []Candidate{c})))
				got := anomalies(t, db)
				require.Len(t, got, 1)
				assert.Equal(t, StatusOpen, Status(got[0].Status))
				assert.Equal(t, tc.next, got[0].Contributors)
				assert.Equal(t, []RelatedScope{llm}, got[0].RelatedScopes)
			})
		})
	}
}

func TestContributorSQL_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		for i, cs := range [][]Contributor{
			nil, // set to NULL below
			nil, // stored as null
			{},
			{{Dimension: DimUser, Value: "5"}},
			{{Dimension: DimApp, Value: "a"}, {Dimension: DimProject, Value: "Apollo", ID: "5"}},
			{{Dimension: DimProject, Value: "5", ID: "55"}, {Dimension: DimAgentType, Value: "Five", ID: "5"}},
		} {
			require.NoError(t, db.Create(&models.SpendAnomaly{ID: uint(i + 1), ScopeType: "llm", ScopeID: uint(i + 1), Currency: "USD",
				Type: "hourly", Granularity: "hour", WindowStart: t0, WindowEnd: t0.Add(time.Hour), Severity: "high", Confidence: "normal",
				OpenedAt: t0, Contributors: cs}).Error)
		}
		// As from before the field: no value at all.
		require.NoError(t, db.Exec("UPDATE spend_anomalies SET contributors = NULL WHERE id = 1").Error)
		for want, by := range map[uint][2]string{5: {DimProject, "5"}, 6: {DimAgentType, "5"}, 0: {DimProject, "Apollo"}} {
			var ids []uint
			require.NoError(t, db.Model(&models.SpendAnomaly{}).Where(ContributorSQL(db), by[0], by[1]).Pluck("id", &ids).Error)
			if want == 0 {
				assert.Empty(t, ids, by)
			} else {
				assert.Equal(t, []uint{want}, ids, by)
			}
		}
	})
}
