package services

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/credhash"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const edgeKey = "12345678901234567890123456789012"

// changeSink collects credential.changed events from a bus.
type changeSink struct {
	mu     sync.Mutex
	events []eventbridge.Event
}

func (c *changeSink) handle(e eventbridge.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
}

// take waits for n events and returns their payloads, and empties the sink.
func (c *changeSink) take(t *testing.T, n int) []eventbridge.CredentialChanged {
	t.Helper()
	require.Eventually(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.events) >= n
	}, 2*time.Second, 5*time.Millisecond, "%d credential.changed events", n)
	time.Sleep(20 * time.Millisecond) // and no more
	c.mu.Lock()
	defer c.mu.Unlock()
	require.Len(t, c.events, n)
	var out []eventbridge.CredentialChanged
	for _, e := range c.events {
		assert.Equal(t, eventbridge.DirDown, e.Dir, "for the edges")
		change, err := eventbridge.ParseCredentialChanged(e.Payload)
		require.NoError(t, err)
		out = append(out, change)
	}
	c.events = nil
	return out
}

func credentialChangedService(t *testing.T) (*Service, *changeSink) {
	t.Helper()
	svc := NewService(setupTestDBForCredentials(t))
	bus := eventbridge.NewBus()
	svc.EventBus = bus
	sink := &changeSink{}
	sub := bus.Subscribe(eventbridge.CredentialChangedTopic, sink.handle)
	t.Cleanup(func() { bus.Unsubscribe(sub) })
	SetEdgeCredentialHasher(edgeKey)
	t.Cleanup(func() { SetEdgeCredentialHasher("") })
	return svc, sink
}

func edgeHash(t *testing.T, secret string) string {
	t.Helper()
	h, err := credhash.New(edgeKey)
	require.NoError(t, err)
	return h.Hash(secret)
}

// Every change to an App key tells the edges, naming the key only by the
// hash they hold for it: no key, no credential ID, no App, no namespace
// (the event reaches every edge of every namespace). Created, activated,
// deactivated, regenerated (the old key, then the new one) and deleted.
func TestCredentialChanged_RaisedForEveryKeyChange(t *testing.T) {
	svc, sink := credentialChangedService(t)

	cred, err := svc.CreateCredential()
	require.NoError(t, err)
	got := sink.take(t, 1)
	assert.Equal(t, eventbridge.CredentialChanged{Hash: edgeHash(t, cred.Secret)}, got[0], "the hash and nothing else")

	require.NoError(t, svc.ActivateCredential(cred.ID))
	assert.Equal(t, edgeHash(t, cred.Secret), sink.take(t, 1)[0].Hash)
	require.NoError(t, svc.DeactivateCredential(cred.ID))
	assert.Equal(t, edgeHash(t, cred.Secret), sink.take(t, 1)[0].Hash)

	old := cred.Secret
	cred, err = svc.GetCredentialByID(cred.ID)
	require.NoError(t, err)
	cred.Secret = "a-regenerated-secret-0123456789abcdef"
	require.NoError(t, svc.rotateCredential(cred))
	got = sink.take(t, 2)
	assert.Equal(t, edgeHash(t, old), got[0].Hash, "the old key first")
	assert.Equal(t, edgeHash(t, cred.Secret), got[1].Hash)

	require.NoError(t, svc.DeleteCredential(cred.ID))
	got = sink.take(t, 1)
	assert.Equal(t, eventbridge.CredentialChanged{Hash: edgeHash(t, cred.Secret)}, got[0], "hashed before the row went")
}

// An App's activation and its key's activation through the App tell the
// edges, still by the key's hash only: not the App or its namespace.
func TestCredentialChanged_RaisedForAppChanges(t *testing.T) {
	svc, sink := credentialChangedService(t)
	cred, err := svc.CreateCredential()
	require.NoError(t, err)
	app := &models.App{Name: "events-app", IsActive: true, CredentialID: cred.ID, Namespace: "eu"}
	require.NoError(t, svc.DB.Create(app).Error)
	sink.take(t, 1)

	want := eventbridge.CredentialChanged{Hash: edgeHash(t, cred.Secret)}
	require.NoError(t, svc.ActivateAppCredential(app.ID))
	assert.Equal(t, want, sink.take(t, 1)[0])
	_, err = svc.SetAppActive(app.ID, false, 0)
	require.NoError(t, err)
	assert.Equal(t, want, sink.take(t, 1)[0])
	require.NoError(t, svc.DeactivateAppCredential(app.ID))
	assert.Equal(t, want, sink.take(t, 1)[0])
}

// No event without a usable MICROGATEWAY_ENCRYPTION_KEY (no hash edges
// could match), and none for a secret this replica cannot read.
func TestCredentialChanged_NotRaisedWithoutAHash(t *testing.T) {
	svc, sink := credentialChangedService(t)
	SetEdgeCredentialHasher("short")
	_, err := svc.CreateCredential()
	require.NoError(t, err)

	SetEdgeCredentialHasher(edgeKey)
	_, ok := credentialChange(&models.Credential{ID: 9, Secret: "refused-credential-reference"})
	assert.False(t, ok, "an unreadable secret")
	time.Sleep(50 * time.Millisecond)
	sink.mu.Lock()
	defer sink.mu.Unlock()
	assert.Empty(t, sink.events)
}

// Deleting a user revokes the keys of the Apps they own and tells the
// edges, but only once the delete commits (TAS-51): a delete that fails
// before the commit raises nothing, and the key stays active.
func TestCredentialChanged_RaisedWhenTheOwnerIsDeleted(t *testing.T) {
	svc, sink := credentialChangedService(t)
	require.NoError(t, svc.DB.Create(&models.User{Email: "first@test.com", Name: "First", IsAdmin: true}).Error)
	owner := &models.User{Email: "owner@test.com", Name: "Owner"}
	require.NoError(t, svc.DB.Create(owner).Error)
	cred, err := svc.CreateCredential()
	require.NoError(t, err)
	app := &models.App{Name: "owned", IsActive: true, CredentialID: cred.ID, UserID: owner.ID}
	require.NoError(t, svc.DB.Create(app).Error)
	require.NoError(t, svc.ActivateCredential(cred.ID))
	sink.take(t, 2)

	boom := errors.New("refused")
	require.NoError(t, svc.DB.Callback().Delete().Before("gorm:delete").Register("test:refuse_user_delete", func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			_ = tx.AddError(boom)
		}
	}))
	require.ErrorIs(t, svc.DeleteUser(owner), boom)
	require.NoError(t, svc.DB.Callback().Delete().Remove("test:refuse_user_delete"))
	time.Sleep(50 * time.Millisecond)
	sink.mu.Lock()
	assert.Empty(t, sink.events, "nothing raised for a delete that did not commit")
	sink.mu.Unlock()
	got, err := svc.GetCredentialByID(cred.ID)
	require.NoError(t, err)
	assert.True(t, got.Active, "rolled back")

	require.NoError(t, svc.DeleteUser(owner))
	assert.Equal(t, eventbridge.CredentialChanged{Hash: edgeHash(t, cred.Secret)}, sink.take(t, 1)[0])
	got, err = svc.GetCredentialByID(cred.ID)
	require.NoError(t, err)
	assert.False(t, got.Active)
}

// goneAtSync records, at each SyncAppGrants, whether the App is deleted.
type goneAtSync struct {
	tykmcp.Service
	s    *Service
	gone []bool
}

func (g *goneAtSync) SyncAppGrants(_ context.Context, appID uint) error {
	var n int64
	err := g.s.DB.Model(&models.App{}).Where("id = ?", appID).Count(&n).Error
	g.gone = append(g.gone, n == 0)
	return err
}

// Deleting an App with its key tells the edges and the Tyk MCP integration
// once it is deleted; a deletion that fails, after the key's row went, tells
// neither.
func TestDeleteApp_ToldAfterTheCommitOnly(t *testing.T) {
	s, db := setupAppTest(t)
	bus := eventbridge.NewBus()
	s.EventBus = bus
	sink := &changeSink{}
	sub := bus.Subscribe(eventbridge.CredentialChangedTopic, sink.handle)
	t.Cleanup(func() { bus.Unsubscribe(sub) })
	SetEdgeCredentialHasher(edgeKey)
	t.Cleanup(func() { SetEdgeCredentialHasher("") })
	syncs := &goneAtSync{s: s}
	s.TykMCP = syncs

	owner := createTestAppUser(t, s, "owner@example.com", "Owner")
	app := &models.App{Name: "A", UserID: owner.ID}
	require.NoError(t, app.Create(db))
	require.NoError(t, app.ActivateCredential(db))
	key, err := s.GetCredentialByID(app.CredentialID)
	require.NoError(t, err)

	refused := errors.New("refused")
	const cb = "test:fail-app-delete"
	require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "apps" {
			_ = tx.AddError(refused)
		}
	}))
	assert.ErrorIs(t, s.DeleteApp(app.ID), refused)
	require.NoError(t, db.Callback().Delete().Remove(cb))
	assert.Empty(t, sink.take(t, 0))
	assert.Empty(t, syncs.gone)
	stored, err := s.GetCredentialByID(app.CredentialID)
	require.NoError(t, err, "the key is kept")
	assert.True(t, stored.Active)

	require.NoError(t, s.DeleteApp(app.ID))
	assert.Equal(t, eventbridge.CredentialChanged{Hash: edgeHash(t, key.Secret)}, sink.take(t, 1)[0])
	assert.Equal(t, []bool{true}, syncs.gone)
}
