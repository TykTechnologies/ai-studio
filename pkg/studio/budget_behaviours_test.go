package studio

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// signalBackend delivers signals as the cluster event log does on the other
// replicas.
type signalBackend struct{}

func (signalBackend) IsLeader() bool { return true }

func (signalBackend) Signal(_ context.Context, name string) error {
	replicas.Deliver(name)
	return nil
}

// The first settings of a budget reach a replica that has read that there are
// none.
func TestBudgetBehaviour_FirstSettingsOnAnotherReplica_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		here, other := services.NewService(db), services.NewService(db)
		s := &Studio{service: other}
		s.watchRelayedChanges(eventbridge.NewBus())
		t.Cleanup(s.relayed.stop)
		replicas.SetBackend(signalBackend{})
		t.Cleanup(func() { replicas.SetBackend(nil) })

		b, err := other.BudgetBehaviour(models.BudgetScopeApp, 1)
		require.NoError(t, err)
		require.Empty(t, b.Thresholds)
		_, err = here.UpdateBudgetBehaviour(context.Background(), models.BudgetScopeApp, 1, func(b *models.BudgetBehaviour) { b.Thresholds = []int{50} })
		require.NoError(t, err)
		assert.Eventually(t, func() bool {
			b, err := other.BudgetBehaviour(models.BudgetScopeApp, 1)
			return err == nil && len(b.Thresholds) == 1 && b.Thresholds[0] == 50
		}, 5*time.Second, 10*time.Millisecond)
	})
}
