package ledger

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func TestWhatIfRuns_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := newHub(t, db)
		noNetwork(t)
		h.put(agentSession(h, "a", "Read", "Read", "mcp__wiki__page").arrived())
		h.work()
		users := []*models.User{{Email: "a@example.test", Name: "A"}, {Email: "b@example.test", Name: "B"}}
		for _, u := range users {
			require.NoError(t, db.Create(u).Error)
		}
		add := func(u int) models.WhatIfResult {
			t.Helper()
			run := models.WhatIfResult{Name: "x", CreatedBy: users[u].ID, Scope: theDay(), Levers: []models.WhatIfLever{{ID: LeverUnusedMCP}}}
			require.NoError(t, AddWhatIf(db, &run))
			return run
		}
		stored := func(id uint) (run models.WhatIfResult) {
			t.Helper()
			require.NoError(t, db.First(&run, id).Error)
			return run
		}
		first, second := add(0), add(1)
		again := first
		again.ID = 0
		require.ErrorIs(t, AddWhatIf(db, &again), ErrWhatIfRunning)
		require.ErrorIs(t, AddWhatIf(db, &models.WhatIfResult{CreatedBy: users[0].ID}), ErrInvalidWhatIf)

		stopped, stop := context.WithCancel(t.Context())
		stop()
		_ = nextWhatIf(stopped, db, nil, time.Now())
		assert.Equal(t, models.WhatIfRunning, stored(first.ID).Status, "the next leader calculates it")

		// It is renamed while it runs.
		require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:rename", func(tx *gorm.DB) {
			require.NoError(t, db.Callback().Update().Remove("test:rename"))
			require.NoError(t, tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE whatif_results SET name = 'new' WHERE id = ?", first.ID).Error)
		}))
		require.NoError(t, nextWhatIf(t.Context(), db, nil, time.Now()))
		got := stored(first.ID)
		assert.Equal(t, []any{models.WhatIfDone, "new", "", "USD"}, []any{got.Status, got.Name, got.Error, got.Currency})
		assert.NotNil(t, got.FinishedAt)
		assert.Equal(t, int64(3), got.Baseline.CoveredCalls)
		assert.Equal(t, []string{"wiki"}, itemNames(got.Levers[0]))
		assert.Equal(t, models.WhatIfRunning, stored(second.ID).Status, "one at a time")

		require.NoError(t, nextWhatIf(t.Context(), db, nil, time.Now().Add(whatIfWait+time.Minute)))
		got = stored(second.ID)
		assert.Equal(t, models.WhatIfFailed, got.Status)
		assert.Contains(t, got.Error, "within an hour")
		assert.Nil(t, got.Levers[0].Projected)

		third := add(0) // the user's last one is done
		require.NoError(t, db.Exec("ALTER TABLE ledger_daily_rollups RENAME TO away").Error)
		require.NoError(t, nextWhatIf(t.Context(), db, nil, time.Now()))
		require.NoError(t, db.Exec("ALTER TABLE away RENAME TO ledger_daily_rollups").Error)
		got = stored(third.ID)
		assert.Equal(t, models.WhatIfFailed, got.Status)
		assert.NotContains(t, got.Error, "ledger_daily_rollups")
		require.NoError(t, nextWhatIf(t.Context(), db, nil, time.Now()), "nothing waits")

		if !config.IsEnterprise() {
			return
		}
		fourth := add(0)
		stopRuns := StartWhatIf(db, leading(), nil)
		assert.Eventually(t, func() bool { return stored(fourth.ID).Status == models.WhatIfDone }, 30*time.Second, 50*time.Millisecond)
		stopRuns()
	})
}
