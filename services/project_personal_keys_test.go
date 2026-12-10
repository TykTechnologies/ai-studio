package services

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/cluster"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

func personalKeyUser(t *testing.T, svc *Service, email string) *models.User {
	t.Helper()
	u := &models.User{Email: email, Name: email, Password: "hash", EmailVerified: true}
	require.NoError(t, svc.DB.Create(u).Error)
	return u
}

// A personal key is a credential of kind personal with its user and no
// App. Every change tells the edges by the key's hash, as App keys do:
// created, rotated (the old key, then the new one), suspended, resumed and
// revoked. A change to the state it already has raises nothing.
func TestPersonalCredential_ChangesTellTheEdges(t *testing.T) {
	svc, sink := credentialChangedService(t)
	ctx := context.Background()
	u := personalKeyUser(t, svc, "personal-events@example.test")

	cred, err := svc.CreatePersonalCredential(ctx, u.ID, "")
	require.NoError(t, err)
	assert.Equal(t, models.CredentialKindPersonal, cred.Kind)
	require.NotNil(t, cred.UserID)
	assert.Equal(t, u.ID, *cred.UserID)
	assert.True(t, cred.Active)
	assert.Equal(t, edgeHash(t, cred.Secret), sink.take(t, 1)[0].Hash)
	_, err = svc.GetAppByCredentialID(cred.ID)
	assert.Error(t, err, "no App owns a personal key")

	_, err = svc.CreatePersonalCredential(ctx, u.ID, "")
	assert.ErrorIs(t, err, projects.ErrConflict, "one live personal key per user")

	old := cred.Secret
	rotated, err := svc.RotatePersonalCredential(ctx, cred.ID)
	require.NoError(t, err)
	assert.NotEqual(t, old, rotated.Secret)
	got := sink.take(t, 2)
	assert.Equal(t, edgeHash(t, old), got[0].Hash, "the old key first")
	assert.Equal(t, edgeHash(t, rotated.Secret), got[1].Hash)
	_, err = svc.GetCredentialBySecret(old)
	assert.Error(t, err, "the old secret no longer authenticates")

	require.NoError(t, svc.SetPersonalCredentialActive(ctx, cred.ID, false, models.CredentialSuspendedPersonalKeysOff))
	assert.Equal(t, edgeHash(t, rotated.Secret), sink.take(t, 1)[0].Hash)
	stored, err := svc.GetCredentialByID(cred.ID)
	require.NoError(t, err)
	assert.False(t, stored.Active)
	assert.Equal(t, models.CredentialSuspendedPersonalKeysOff, stored.SuspendedReason)

	// Another reason while off: recorded, nothing for the edges.
	require.NoError(t, svc.SetPersonalCredentialActive(ctx, cred.ID, false, models.CredentialSuspendedTooFewMemberships))
	stored, err = svc.GetCredentialByID(cred.ID)
	require.NoError(t, err)
	assert.Equal(t, models.CredentialSuspendedTooFewMemberships, stored.SuspendedReason)

	require.NoError(t, svc.SetPersonalCredentialActive(ctx, cred.ID, true, "ignored"))
	assert.Equal(t, edgeHash(t, rotated.Secret), sink.take(t, 1)[0].Hash)
	stored, err = svc.GetCredentialByID(cred.ID)
	require.NoError(t, err)
	assert.True(t, stored.Active)
	assert.Empty(t, stored.SuspendedReason)

	require.NoError(t, svc.DeletePersonalCredential(ctx, cred.ID))
	assert.Equal(t, edgeHash(t, rotated.Secret), sink.take(t, 1)[0].Hash)
	_, err = svc.GetCredentialBySecret(rotated.Secret)
	assert.Error(t, err, "revoked")

	// The user may hold a new one after revoking.
	_, err = svc.CreatePersonalCredential(ctx, u.ID, models.CredentialSuspendedTooFewMemberships)
	require.NoError(t, err)
	sink.take(t, 1)
}

// The personal key calls change personal keys only, and the credentials
// API and service refuse personal keys: their owner rotates or revokes
// them, and the rules switch them on and off.
func TestPersonalCredential_KeptApartFromAppKeys(t *testing.T) {
	svc := NewService(setupTestDBForCredentials(t))
	ctx := context.Background()
	u := personalKeyUser(t, svc, "personal-apart@example.test")

	appKey, err := svc.CreateCredential()
	require.NoError(t, err)
	_, err = svc.RotatePersonalCredential(ctx, appKey.ID)
	assert.ErrorIs(t, err, projects.ErrConflict)
	assert.ErrorIs(t, svc.SetPersonalCredentialActive(ctx, appKey.ID, true, ""), projects.ErrConflict)
	assert.ErrorIs(t, svc.DeletePersonalCredential(ctx, appKey.ID), projects.ErrConflict)

	cred, err := svc.CreatePersonalCredential(ctx, u.ID, models.CredentialSuspendedTooFewMemberships)
	require.NoError(t, err)
	assert.False(t, cred.Active)
	assert.ErrorIs(t, svc.ActivateCredential(cred.ID), projects.ErrManagedByProject)
	assert.ErrorIs(t, svc.DeactivateCredential(cred.ID), projects.ErrManagedByProject)
	assert.ErrorIs(t, svc.DeleteCredential(cred.ID), projects.ErrManagedByProject)
	cred.Secret = "a-replaced-secret-0123456789abcdefgh"
	assert.ErrorIs(t, svc.UpdateCredential(cred), projects.ErrManagedByProject)
	stored, err := svc.GetCredentialByID(cred.ID)
	require.NoError(t, err)
	assert.False(t, stored.Active, "still suspended")
	assert.NotEqual(t, cred.Secret, stored.Secret)
}

// Rotating a personal key on one replica: the old secret stops working on
// another replica at once (both read the key from the database), and the
// credential.changed event for the old key reaches the other replica's bus
// through the cluster event log, to be passed on to the edges it holds.
func TestPersonalCredential_RotateReachesEveryReplica_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 8)
	SetEdgeCredentialHasher(edgeKey)
	t.Cleanup(func() { SetEdgeCredentialHasher("") })

	replica := func(name string) (*Service, *changeSink) {
		svc := NewService(db)
		bus := eventbridge.NewBus()
		svc.EventBus = bus
		log := cluster.NewLog(db, name, cluster.LogOptions{PollInterval: 50 * time.Millisecond})
		require.NoError(t, log.Start(context.Background()))
		t.Cleanup(log.Stop)
		relay := cluster.NewRelay(log, bus, cluster.RelayOptions{})
		relay.Start()
		t.Cleanup(relay.Stop)
		sink := &changeSink{}
		sub := bus.Subscribe(eventbridge.CredentialChangedTopic, sink.handle)
		t.Cleanup(func() { bus.Unsubscribe(sub) })
		return svc, sink
	}
	a, sinkA := replica("replica-a")
	b, sinkB := replica("replica-b")
	ctx := context.Background()
	u := personalKeyUser(t, a, "personal-cluster@example.test")

	cred, err := a.CreatePersonalCredential(ctx, u.ID, "")
	require.NoError(t, err)
	sinkA.take(t, 1)
	sinkB.take(t, 1)
	found, err := b.GetCredentialBySecret(cred.Secret)
	require.NoError(t, err)
	assert.Equal(t, cred.ID, found.ID)

	rotated, err := a.RotatePersonalCredential(ctx, cred.ID)
	require.NoError(t, err)
	_, err = b.GetCredentialBySecret(cred.Secret)
	assert.Error(t, err, "the old secret is refused on replica b")
	found, err = b.GetCredentialBySecret(rotated.Secret)
	require.NoError(t, err)
	assert.Equal(t, cred.ID, found.ID)

	sinkA.take(t, 2)
	got := sinkB.take(t, 2)
	assert.Equal(t, edgeHash(t, cred.Secret), got[0].Hash, "replica b tells its edges to drop the old key")
	assert.Equal(t, edgeHash(t, rotated.Secret), got[1].Hash)
}

// failingMemberships is a projects service whose membership cleanup after
// a disable fails.
type failingMemberships struct{ projects.Service }

func (failingMemberships) UserDeactivated(context.Context, uint) error {
	return assert.AnError
}

// Disabling a user switches their personal key off in the disable's own
// transaction (with the edges told), so the key never outlives the account
// when ending the memberships afterwards fails.
func TestPersonalCredential_OffWhenTheUserIsDisabled(t *testing.T) {
	svc, sink := credentialChangedService(t)
	ctx := context.Background()
	svc.Projects = failingMemberships{svc.ProjectsService()}
	u := personalKeyUser(t, svc, "personal-disabled@example.test")
	cred, err := svc.CreatePersonalCredential(ctx, u.ID, "")
	require.NoError(t, err)
	sink.take(t, 1)

	_, err = svc.SetUserDisabled(0, u.ID, true)
	require.NoError(t, err)
	stored, err := svc.GetCredentialByID(cred.ID)
	require.NoError(t, err)
	assert.False(t, stored.Active)
	assert.Equal(t, models.CredentialSuspendedMembershipRemoved, stored.SuspendedReason)
	assert.Equal(t, edgeHash(t, cred.Secret), sink.take(t, 1)[0].Hash)
}
