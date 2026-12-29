package services

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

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

// A WAG agent's binding committed by provisioning, which does not hold the
// App's row, while somebody who is no administrator approves the App: it is
// never approved. The binding commits right after the approval's first read of
// the App's bindings.
func TestWAGApproval_BindingCommittedMeanwhile_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 6)
	s := NewService(db)
	user := &models.User{Email: "race@example.com", Name: "Race"}
	require.NoError(t, db.Create(user).Error)
	for name, approve := range map[string]func(appID uint){
		"activate": func(appID uint) { _, _ = s.SetAppActive(appID, true, user.ID) },
		"approve":  func(appID uint) { _, _ = s.ApproveTokenBinding(appID, user.ID) },
	} {
		t.Run(name, func(t *testing.T) {
			app := pendingWAGAgent(t, s, "agent-"+name)
			var binding models.AppTokenBinding
			require.NoError(t, db.Where("app_id = ?", app.ID).First(&binding).Error)
			require.NoError(t, db.Delete(&models.AppTokenBinding{}, binding.ID).Error)
			binding.ID = 0

			var once sync.Once
			require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:commit_binding", func(tx *gorm.DB) {
				if _, inTx := tx.Statement.ConnPool.(gorm.TxCommitter); inTx && tx.Statement.Table == "app_token_bindings" {
					once.Do(func() { assert.NoError(t, db.Session(&gorm.Session{NewDB: true}).Create(&binding).Error) })
				}
			}))
			approve(app.ID)
			require.NoError(t, db.Callback().Query().Remove("test:commit_binding"))

			require.NotZero(t, binding.ID, "the binding was committed during the approval")
			assert.Equal(t, models.TokenBindingPending, tokenBindingStatus(t, db, app.ID))
		})
	}
}

// An administrator moves a pending client to an issuer that accepts WAGs while
// somebody who is no administrator approves it: the approval waits for the
// move and checks what it left, so the client is not approved.
func TestWAGApproval_ClientMovedMeanwhile_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 6)
	s := NewService(db)
	user := &models.User{Email: "race@example.com", Name: "Race"}
	require.NoError(t, db.Create(user).Error)
	ordinary, accepts := wagIssuer(t, db, false), wagIssuer(t, db, true)
	for name, approve := range map[string]func(appID uint) error{
		"activate": func(appID uint) error { _, err := s.SetAppActive(appID, true, user.ID); return err },
		"approve":  func(appID uint) error { _, err := s.ApproveTokenBinding(appID, user.ID); return err },
	} {
		t.Run(name, func(t *testing.T) {
			app := pendingAgentOf(t, s, "agent-"+name, ordinary)
			move := db.Begin()
			defer move.Rollback()
			require.NoError(t, move.Model(&models.AppTokenBinding{}).Where("app_id = ?", app.ID).Update("issuer_id", accepts).Error)
			var mover int
			require.NoError(t, move.Raw("SELECT pg_backend_pid()").Scan(&mover).Error)
			approved := make(chan error, 1)
			go func() { approved <- approve(app.ID) }()
			require.Eventually(t, func() bool {
				var n int64
				err := db.Raw("SELECT count(*) FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid))", mover).Scan(&n).Error
				return err == nil && n > 0
			}, 10*time.Second, 10*time.Millisecond, "the approval waits for the move")
			require.NoError(t, move.Commit().Error)
			select {
			case err := <-approved:
				assert.ErrorIs(t, err, ErrWAGApprovalNeedsAdmin)
			case <-time.After(20 * time.Second):
				t.Fatal("the approval did not finish")
			}
			assertStillPending(t, s, app.ID)
		})
	}
}

// An administrator activates a WAG agent, which approves it, while another
// rejects it: exactly one decides. A rejected one is revoked with its key off,
// and its binding stays rejected.
func TestRejectTokenBinding_WAGWhileActivated_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 6)
	s := NewService(db)
	admin := &models.User{Email: "race@example.com", Name: "Race", IsAdmin: true}
	require.NoError(t, db.Create(admin).Error)
	for i := range 40 {
		app := pendingWAGAgent(t, s, fmt.Sprintf("agent-%d", i))
		var wg sync.WaitGroup
		var rejected, activated error
		start := make(chan struct{})
		for _, f := range []func(){
			func() { rejected = s.RejectTokenBinding(app.ID, admin.ID) },
			func() { _, activated = s.SetAppActive(app.ID, true, admin.ID) },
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

		stored, status := storedApp(t, s, app.ID), tokenBindingStatus(t, db, app.ID)
		if rejected == nil {
			assert.Equal(t, models.TokenBindingRejected, status, "agent %d", i)
			assert.Equal(t, models.AgentStatusRevoked, stored.AgentStatus, "agent %d", i)
			assert.False(t, stored.Credential.Active, "agent %d", i)
			continue
		}
		assert.True(t, errors.Is(rejected, ErrTokenBindingNotPending) || errors.Is(rejected, ErrAgentInUse), "%v", rejected)
		require.NoError(t, activated, "agent %d", i)
		assert.Equal(t, models.TokenBindingApproved, status, "agent %d", i)
		assert.Equal(t, models.AgentStatusActive, stored.AgentStatus, "agent %d", i)
		assert.True(t, stored.IsActive, "agent %d", i)
	}
}
