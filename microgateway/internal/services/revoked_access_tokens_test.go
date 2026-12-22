package services

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

func revokedEvent(t *testing.T, tokens ...string) eventbridge.Event {
	t.Helper()
	var hashes []string
	for _, tok := range tokens {
		hashes = append(hashes, tokenHashOf(tok))
	}
	payload, err := json.Marshal(eventbridge.OAuthTokensRevoked{Hashes: hashes})
	require.NoError(t, err)
	return eventbridge.Event{ID: "revoked", Payload: payload}
}

func storedTokens(t *testing.T, db *gorm.DB, token string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Unscoped().Model(&database.AccessTokenEdge{}).Where("token_hash = ?", tokenHashOf(token)).Count(&n).Error)
	return n
}

// znqr.315: a revocation whose deletion fails takes effect at once, and the
// deletion is retried until the row is gone. The lock is a real one, held by
// another connection's write: shared-cache SQLite refuses the DELETE at once
// ("database table is locked"), a database file after its busy timeout
// ("database is locked"); the token is refused during that wait too.
func TestRevocation_FailedDeleteIsRefusedAndRetried(t *testing.T) {
	const busyTimeout = 300 * time.Millisecond
	for _, tc := range []struct {
		name, dsn, want string
		waits           bool
	}{
		{"shared cache", "file:revocation_locked?mode=memory&cache=shared", "database table is locked", false},
		{"file", fmt.Sprintf("%s?_busy_timeout=%d", filepath.Join(t.TempDir(), "edge.db"), busyTimeout.Milliseconds()), "database is locked", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			open := func() *gorm.DB {
				db, err := gorm.Open(sqlite.Open(tc.dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
				require.NoError(t, err)
				sqlDB, err := db.DB()
				require.NoError(t, err)
				t.Cleanup(func() { sqlDB.Close() })
				return db
			}
			db, other := open(), open()
			require.NoError(t, database.Migrate(db))
			hub := &fakeTokenHub{answer: func(string) (*pb.AccessTokenValidationResponse, error) { return nil, errors.New("not asked") }}
			revokedTokens = newRevokedAccessTokens()
			a := newCachingAdapter(db)
			a.SetAccessTokenResolver(hub)

			token := mintedToken(31501)
			row := func(tok string) *database.AccessTokenEdge {
				return &database.AccessTokenEdge{TokenHash: tokenHashOf(tok), ClientID: "c", UserID: 1, AppID: 7, ExpiresAt: time.Now().Add(time.Hour)}
			}
			require.NoError(t, db.Create(row(token)).Error)
			_, err := a.GetValidAccessTokenByToken(token)
			require.NoError(t, err)

			failures := make(chan string, 100)
			require.NoError(t, db.Callback().Delete().After("gorm:delete").Register("test:failures", func(tx *gorm.DB) {
				if tx.Error != nil {
					failures <- tx.Error.Error()
				}
			}))
			lock := other.Begin()
			require.NoError(t, lock.Error)
			defer lock.Rollback()
			require.NoError(t, lock.Create(row(mintedToken(31505))).Error)

			handled := make(chan struct{})
			go func() {
				defer close(handled)
				OAuthTokensRevokedHandler(db)(revokedEvent(t, token))
			}()
			require.Eventually(t, func() bool { return revokedTokens.has(tokenHashOf(token)) }, 5*time.Second, time.Millisecond)
			_, err = a.GetValidAccessTokenByToken(token)
			assert.Error(t, err)
			if tc.waits {
				assert.Empty(t, failures, "refused while the deletion still waits for the lock")
			}
			<-handled
			for range 2 { // the event's own deletion, and a retry
				select {
				case failure := <-failures:
					assert.Contains(t, failure, tc.want)
				case <-time.After(10 * time.Second):
					t.Fatal("the deletion was not tried again")
				}
			}
			_, err = a.GetValidAccessTokenByToken(token)
			assert.Error(t, err, "refused although its row is still here")
			assert.Zero(t, hub.calls.Load(), "a revoked token is not asked about")

			require.NoError(t, lock.Rollback().Error)
			require.Eventually(t, func() bool {
				var n int64
				err := db.Unscoped().Model(&database.AccessTokenEdge{}).Where("token_hash = ?", tokenHashOf(token)).Count(&n).Error
				return err == nil && n == 0
			}, 10*time.Second, 10*time.Millisecond)
			_, err = a.GetValidAccessTokenByToken(token)
			assert.Error(t, err)
		})
	}
}

// znqr.315: the control plane answers "valid", the revocation arrives, and
// only then is the answer stored: the token is refused and its row does not
// stay.
func TestRevocation_LookupInFlightDoesNotStoreTheToken(t *testing.T) {
	token := mintedToken(31502)
	var a *GatewayServiceAdapter
	hub := &fakeTokenHub{answer: func(hash string) (*pb.AccessTokenValidationResponse, error) {
		answer := validAnswer(hash, 315)
		OAuthTokensRevokedHandler(a.db)(revokedEvent(t, token))
		return answer, nil
	}}
	a = newLookupAdapter(t, hub)

	_, err := a.GetValidAccessTokenByToken(token)
	assert.Error(t, err)
	assert.Zero(t, storedTokens(t, a.db, token))
	_, err = a.GetValidAccessTokenByToken(token)
	assert.Error(t, err)
	assert.EqualValues(t, 1, hub.calls.Load())
}

// A snapshot taken before the revocation does not bring the token back.
func TestRevocation_OlderSnapshotDoesNotBringTheTokenBack(t *testing.T) {
	a := newLookupAdapter(t, &fakeTokenHub{})
	revoked, kept := mintedToken(31503), mintedToken(31504)
	OAuthTokensRevokedHandler(a.db)(revokedEvent(t, revoked))
	now := timestamppb.Now()
	config := func(id uint32, tok string) *pb.AccessTokenConfig {
		return &pb.AccessTokenConfig{Id: id, TokenHash: tokenHashOf(tok), ClientId: "c", UserId: 1, AppId: 7, CreatedAt: now, UpdatedAt: now,
			ExpiresAt: timestamppb.New(time.Now().Add(time.Hour))}
	}
	require.NoError(t, NewEdgeSyncService(a.db, "").SyncConfiguration(&pb.ConfigurationSnapshot{Version: "older", SnapshotTime: now,
		AccessTokens: []*pb.AccessTokenConfig{config(1, revoked), config(2, kept)}}))
	_, err := a.GetValidAccessTokenByToken(revoked)
	assert.Error(t, err)
	assert.Zero(t, storedTokens(t, a.db, revoked))
	_, err = a.GetValidAccessTokenByToken(kept)
	assert.NoError(t, err)
}

// The hashes kept are bounded, and one whose row could not be deleted is
// never dropped for the bound.
func TestRevokedAccessTokens_Bounded(t *testing.T) {
	db, _ := openCountingDB(t)
	s := newRevokedAccessTokens()
	s.max = 10
	s.pending[db] = map[string]struct{}{"stuck": {}}
	s.until["stuck"] = time.Now().Add(-time.Minute)
	for i := range 100 {
		s.revoke(db, []string{fmt.Sprint(i)})
	}
	assert.LessOrEqual(t, len(s.until), 11)
	assert.True(t, s.has("stuck"), "its row may still be here")
	assert.True(t, s.has("99"))
	assert.False(t, s.has("0"), "the oldest goes first")
}
