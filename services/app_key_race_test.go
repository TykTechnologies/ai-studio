package services

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An agent that was never approved is suspended and resumed by its owner while
// someone who may not approve it switches its key on, by the App or by the key:
// whichever comes first, the key stays off. SQLite has one writer at a time, so
// only Postgres shows it.
func TestAgentKeyNeedsApproval_WhileResumed_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	require.NoError(t, models.InitModels(db))
	s := NewService(db)
	owner := &models.User{Email: "race@example.com", Name: "Race"}
	require.NoError(t, db.Create(owner).Error)

	for i := 0; i < 40; i++ {
		app := &models.App{Name: fmt.Sprintf("agent-%d", i), UserID: owner.ID, Kind: models.AppKindAgent}
		require.NoError(t, app.Create(db))
		_, err := s.SetOwnAgentStatus(app.ID, models.AgentStatusSuspended, owner.ID)
		require.NoError(t, err)

		var wg sync.WaitGroup
		start := make(chan struct{})
		run := func(f func()) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				f()
			}()
		}
		run(func() {
			_, err := s.SetOwnAgentStatus(app.ID, models.AgentStatusActive, owner.ID)
			assert.NoError(t, err)
		})
		for _, on := range []func() error{
			func() error { return s.ActivateAppCredentialFor(app.ID, false) },
			func() error { return s.ActivateCredentialFor(app.CredentialID, false) },
		} {
			run(func() {
				for n := 0; n < 3; n++ {
					err := on()
					assert.True(t, errors.Is(err, ErrAgentSuspended) || errors.Is(err, ErrAgentKeyNeedsPublish), "%v", err)
				}
			})
		}
		close(start)
		wg.Wait()

		key, err := s.GetCredentialByID(app.CredentialID)
		require.NoError(t, err)
		require.False(t, key.Active, "agent %d", i)
	}
}
