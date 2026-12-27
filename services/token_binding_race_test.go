package services

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An agent's App is switched on, which approves it, and it is rejected at the
// same moment: exactly one of them succeeds. It is on and approved, or gone with
// its key and its binding. SQLite has one writer at a time, so only Postgres
// shows it.
func TestRejectTokenBinding_WhileActivated_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 6)
	require.NoError(t, models.InitModels(db))
	s := NewService(db)
	owner := &models.User{Email: "race@example.com", Name: "Race"}
	require.NoError(t, db.Create(owner).Error)

	for i := 0; i < 40; i++ {
		app := &models.App{Name: fmt.Sprintf("agent-%d", i), UserID: owner.ID, Kind: models.AppKindAgent}
		require.NoError(t, app.Create(db))
		off := false
		_, _, err := s.setAppGovernanceState(app.ID, &off, map[string]string{TokenClientPendingApprovalFlag: TokenClientPendingApprovalValue}, "test", tokenClientFlagSetter)
		require.NoError(t, err)
		require.NoError(t, models.CreateAppBinding(db, &models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingTokenClient,
			IssuerID: 1, TenantID: "t", ClientID: app.Name, ApprovalStatus: models.TokenBindingPending}))

		var wg sync.WaitGroup
		var rejected, approved error
		start := make(chan struct{})
		for _, f := range []func(){
			func() { rejected = s.RejectTokenBinding(app.ID, owner.ID) },
			func() { _, approved = s.SetAppActive(app.ID, true, owner.ID) },
		} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				f()
			}()
		}
		close(start)
		wg.Wait()

		count := func(model any, where string, arg any) (n int64) {
			require.NoError(t, db.Model(model).Where(where, arg).Count(&n).Error)
			return n
		}
		keys, bindings := count(&models.Credential{}, "id = ?", app.CredentialID), count(&models.AppTokenBinding{}, "app_id = ?", app.ID)
		stored, err := s.GetAppByID(app.ID)
		if rejected == nil {
			require.ErrorIs(t, err, gorm.ErrRecordNotFound, "agent %d", i)
			assert.Error(t, approved, "agent %d", i)
			assert.Equal(t, [2]int64{0, 0}, [2]int64{keys, bindings}, "agent %d: its key and its binding", i)
			continue
		}
		assert.True(t, errors.Is(rejected, ErrTokenBindingNotPending) || errors.Is(rejected, ErrAgentInUse), "%v", rejected)
		require.NoError(t, err, "agent %d", i)
		require.NoError(t, approved, "agent %d", i)
		assert.True(t, stored.IsActive, "agent %d", i)
		assert.Equal(t, [2]int64{1, 1}, [2]int64{keys, bindings}, "agent %d: its key and its binding", i)
	}
}
