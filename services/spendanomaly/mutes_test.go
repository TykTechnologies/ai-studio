package spendanomaly

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// muteFixture stores an App, an LLM and a Group and returns their ids.
func muteFixture(t *testing.T, db *gorm.DB) (appID, llmID, groupID uint) {
	t.Helper()
	app := models.App{Name: "Support bot"}
	require.NoError(t, app.Create(db))
	llm := models.LLM{Name: "gpt"}
	require.NoError(t, db.Create(&llm).Error)
	group := models.Group{Name: "Team A"}
	require.NoError(t, db.Create(&group).Error)
	return app.ID, llm.ID, group.ID
}

func TestValidateMute_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		appID, llmID, groupID := muteFixture(t, db)
		now := t0
		rules := MuteRules{Now: now}
		mute := func(scope string, id uint) models.SpendAnomalyMute {
			return models.SpendAnomalyMute{ScopeType: scope, ScopeID: id, StartsAt: now,
				EndsAt: now.Add(time.Hour), Reason: "deploy"}
		}

		for name, m := range map[string]models.SpendAnomalyMute{
			"app": mute("app", appID), "llm": mute("llm", llmID), "org": mute("org", 0),
		} {
			assert.NoError(t, s.ValidateMute(ctx, m, rules, true), name)
		}
		slack := mute("app", appID)
		slack.StartsAt = now.Add(-30 * time.Second)
		assert.NoError(t, s.ValidateMute(ctx, slack, rules, true), "a start within a minute of now")
		running := mute("app", appID)
		running.StartsAt = now.Add(-2 * time.Hour)
		assert.NoError(t, s.ValidateMute(ctx, running, rules, false), "an unchanged start may be in the past")
		assert.NoError(t, s.ValidateMute(ctx, mute("team", groupID), MuteRules{Now: now, TeamScopeActive: true}, true))

		bad := map[string]models.SpendAnomalyMute{}
		m := mute("app", appID)
		m.Reason = "  "
		bad["no reason"] = m
		m = mute("app", appID)
		m.Reason = strings.Repeat("x", muteReasonMax+1)
		bad["long reason"] = m
		m = mute("app", appID)
		m.EndsAt = time.Time{}
		bad["no end"] = m
		bad["past start"] = running
		m = mute("app", appID)
		m.EndsAt = m.StartsAt
		bad["empty period"] = m
		bad["org id"] = mute("org", 3)
		bad["unknown scope"] = mute("user", 1)
		bad["missing app"] = mute("app", appID+100)
		bad["missing llm"] = mute("llm", llmID+100)
		bad["team in CE"] = mute("team", groupID)
		for name, m := range bad {
			assert.ErrorIs(t, s.ValidateMute(ctx, m, rules, true), ErrInvalidMute, name)
		}
		missingTeam := mute("team", groupID+100)
		assert.ErrorIs(t, s.ValidateMute(ctx, missingTeam, MuteRules{Now: now, TeamScopeActive: true}, true), ErrInvalidMute)
	})
}

func TestUpdateAndCancelMute_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, clk := newTestStore(db)
		ctx := context.Background()
		appID, _, _ := muteFixture(t, db)
		rules := MuteRules{Now: t0}
		m := models.SpendAnomalyMute{ScopeType: "app", ScopeID: appID, StartsAt: t0,
			EndsAt: t0.Add(time.Hour), Reason: "deploy", CreatedBy: 4}
		require.NoError(t, s.CreateMute(ctx, &m))

		// A running mute keeps its past start; a later rules.Now does not refuse it.
		later := MuteRules{Now: t0.Add(30 * time.Minute)}
		got, err := s.UpdateMute(ctx, m.ID, false, later, func(stored models.SpendAnomalyMute) (models.SpendAnomalyMute, error) {
			stored.EndsAt = t0.Add(3 * time.Hour)
			stored.CreatedBy = 99
			return stored, nil
		})
		require.NoError(t, err)
		assert.True(t, got.EndsAt.Equal(t0.Add(3*time.Hour)))
		assert.Equal(t, uint(4), got.CreatedBy, "the creator stays")

		_, err = s.UpdateMute(ctx, m.ID, false, later, func(stored models.SpendAnomalyMute) (models.SpendAnomalyMute, error) {
			stored.StartsAt = t0.Add(-time.Hour)
			return stored, nil
		})
		assert.ErrorIs(t, err, ErrInvalidMute, "a moved start is checked")
		_, err = s.UpdateMute(ctx, m.ID, false, rules, func(stored models.SpendAnomalyMute) (models.SpendAnomalyMute, error) {
			stored.ScopeType, stored.ScopeID = "org", 0
			return stored, nil
		})
		assert.ErrorIs(t, err, ErrInvalidMute, "the scope cannot change")
		_, err = s.UpdateMute(ctx, m.ID+100, false, rules, func(stored models.SpendAnomalyMute) (models.SpendAnomalyMute, error) {
			return stored, nil
		})
		assert.ErrorIs(t, err, ErrNotFound)

		clk.t = t0.Add(10 * time.Minute)
		cancelled, err := s.CancelMute(ctx, m.ID)
		require.NoError(t, err)
		require.NotNil(t, cancelled.CancelledAt)
		assert.True(t, cancelled.CancelledAt.Equal(clk.t))
		clk.t = t0.Add(20 * time.Minute)
		again, err := s.CancelMute(ctx, m.ID)
		require.NoError(t, err)
		assert.True(t, again.CancelledAt.Equal(t0.Add(10*time.Minute)), "cancelling again changes nothing")
		_, err = s.CancelMute(ctx, m.ID+100)
		assert.ErrorIs(t, err, ErrNotFound)

		_, err = s.UpdateMute(ctx, m.ID, false, later, func(stored models.SpendAnomalyMute) (models.SpendAnomalyMute, error) {
			return stored, nil
		})
		assert.ErrorIs(t, err, ErrMuteCancelled)
		revived, err := s.UpdateMute(ctx, m.ID, true, later, func(stored models.SpendAnomalyMute) (models.SpendAnomalyMute, error) {
			stored.Reason = "deploy, again"
			return stored, nil
		})
		require.NoError(t, err)
		assert.Nil(t, revived.CancelledAt)
		var row models.SpendAnomalyMute
		require.NoError(t, db.Take(&row, m.ID).Error)
		assert.Nil(t, row.CancelledAt)
		assert.Equal(t, "deploy, again", row.Reason)
	})
}

func TestMuteStoreOverlapping_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
		ptrAt := func(h int) *time.Time { v := at(h); return &v }
		rows := []models.SpendAnomalyMute{
			{ScopeType: "org", StartsAt: at(0), EndsAt: at(2), Reason: "a"},                         // overlaps
			{ScopeType: "org", StartsAt: at(-3), EndsAt: at(1), Reason: "b"},                        // ends at the window start
			{ScopeType: "org", StartsAt: at(3), EndsAt: at(5), Reason: "c"},                         // starts at the window end
			{ScopeType: "org", StartsAt: at(0), EndsAt: at(9), Reason: "d", CancelledAt: ptrAt(2)},  // cancelled mid-window
			{ScopeType: "app", ScopeID: 7, StartsAt: at(2), EndsAt: at(9), Reason: "e"},             // overlaps
			{ScopeType: "org", StartsAt: at(-5), EndsAt: at(9), Reason: "f", CancelledAt: ptrAt(1)}, // cancelled at the window start
			{ScopeType: "org", StartsAt: at(2), EndsAt: at(9), Reason: "g", CancelledAt: ptrAt(0)},  // cancelled before it started
			{ScopeType: "org", StartsAt: at(1), EndsAt: at(2), Reason: "h", CancelledAt: ptrAt(8)},  // cancelled after it ended
		}
		require.NoError(t, db.Create(&rows).Error)
		got, err := NewMuteStore(db).Overlapping(ctx, at(1), at(3))
		require.NoError(t, err)
		ends := map[string]time.Time{}
		var reasons []string
		for _, m := range got {
			reasons = append(reasons, m.Reason)
			ends[m.Reason] = m.EndsAt
		}
		assert.Equal(t, []string{"a", "d", "e", "h"}, reasons)
		assert.True(t, ends["d"].Equal(at(2)), "a cancelled mute ends at its cancellation")
		assert.True(t, ends["h"].Equal(at(2)), "a later cancellation leaves the end")
	})
}

// A mute cancelled mid-way keeps its elapsed part out of evaluation; the
// remainder is evaluated. One cancelled before it started covers nothing.
func TestCancelledMuteCoversTheTimeInForce_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, clk := newTestStore(db)
		ctx := context.Background()
		appID, _, _ := muteFixture(t, db)
		hour := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
		mid := models.SpendAnomalyMute{ScopeType: "app", ScopeID: appID, StartsAt: hour(0), EndsAt: hour(6), Reason: "mid"}
		require.NoError(t, s.CreateMute(ctx, &mid))
		early := models.SpendAnomalyMute{ScopeType: "app", ScopeID: appID, StartsAt: hour(8), EndsAt: hour(10), Reason: "early"}
		require.NoError(t, s.CreateMute(ctx, &early))
		clk.t = hour(2).Add(30 * time.Minute)
		_, err := s.CancelMute(ctx, mid.ID)
		require.NoError(t, err)
		_, err = s.CancelMute(ctx, early.ID)
		require.NoError(t, err)

		src := NewMuteStore(db)
		inForce := func(h int) []string {
			got, err := src.Overlapping(ctx, hour(h), hour(h+1))
			require.NoError(t, err)
			var r []string
			for _, m := range got {
				r = append(r, m.Reason)
			}
			return r
		}
		assert.Equal(t, []string{"mid"}, inForce(1), "elapsed hour stays muted")
		assert.Equal(t, []string{"mid"}, inForce(2), "the hour of the cancellation is partly muted")
		assert.Empty(t, inForce(3), "the remainder is evaluated")
		assert.Empty(t, inForce(8), "cancelled before it started")
		assert.Empty(t, inForce(9))
	})
}
