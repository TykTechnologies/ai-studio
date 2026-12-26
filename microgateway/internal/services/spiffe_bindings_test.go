package services

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// holdSPIFFE has store hold bindings as the control plane's live ones.
func holdSPIFFE(t *testing.T, store *TokenBindingStore, bindings ...*pb.SPIFFEBinding) {
	t.Helper()
	store.ApplySPIFFEBindings(&pb.TokenBindingTable{SpiffeBindings: &pb.SPIFFEBindings{Bindings: bindings}})
}

// TAS-84 znqr.401: a JWT-SVID is accepted only while the control plane lists
// its SPIFFE ID as live for the agent App it is bound to, whatever the
// snapshot says.
func TestAuthenticateWorkload_NeedsALiveBinding(t *testing.T) {
	resetInstalledTokenAuth(t)
	t.Cleanup(ForgetAgents)
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.Migrate(db))
	keepLists(t, db)
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(func() { store.Close() })
	held := &database.App{Name: "bot", IsActive: true}
	require.NoError(t, db.Create(held).Error)
	id := uint32(held.ID)
	const bot = "spiffe://example.org/bot"
	snapshot := func(status string) {
		installAgentApps([]*pb.AgentAppConfig{{AppId: id, Status: status, Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: bot}}}}, time.Time{}, time.Time{})
	}
	auth := func(s *TokenBindingStore) error {
		_, err := NewTokenAuthenticator(db, tokenFakeDecrypt, s).authenticateWorkload(context.Background(), &tokenauth.Result{SPIFFEID: bot, Actor: bot, Identity: attestedWorkload(bot)})
		return err
	}
	refused := func(err error, code string, msg string) {
		t.Helper()
		var e *authidentity.Error
		require.ErrorAs(t, err, &e, msg)
		assert.Equal(t, code, e.Code, msg)
	}
	live := &pb.SPIFFEBinding{SpiffeId: bot, AppId: id}

	snapshot(models.AgentStatusActive)
	refused(auth(nil), authidentity.ErrInvalidToken, "no table")
	refused(auth(store), authidentity.ErrInvalidToken, "never sent any")
	assert.Equal(t, tokenauth.ReasonUnboundSPIFFEID, tokenauth.ReasonOf(auth(store)))
	assert.Equal(t, tokenbinding.SPIFFEBindingsHash(nil), store.SPIFFEBindingsHash(), "so the edge does not ask")
	store.ApplySPIFFEBindings(&pb.TokenBindingTable{Full: true})
	var rows int64
	require.NoError(t, db.Model(&database.HubList{}).Where("kind = ?", hubListSPIFFEBindings).Count(&rows).Error)
	assert.Zero(t, rows, "an edge without SPIFFE bindings stores nothing")

	holdSPIFFE(t, store, live)
	require.NoError(t, auth(store))
	store.ApplySPIFFEBindings(&pb.TokenBindingTable{})
	require.NoError(t, auth(store), "a delta without them changes nothing")
	holdSPIFFE(t, store, &pb.SPIFFEBinding{SpiffeId: bot, AppId: id + 1})
	refused(auth(store), authidentity.ErrInvalidToken, "moved to another agent")
	holdSPIFFE(t, store, live)
	store.ApplySPIFFEBindings(&pb.TokenBindingTable{Full: true})
	refused(auth(store), authidentity.ErrInvalidToken, "a full table without them, as an older control plane sends it")

	// A suspended or revoked agent that is then deleted: it leaves the
	// suspended list, and the snapshot is older than either. A revoked one
	// stays revoked.
	for status, deleted := range map[string]string{models.AgentStatusSuspended: authidentity.ErrInvalidToken, models.AgentStatusRevoked: authidentity.ErrAgentSuspended} {
		ForgetAgents()
		snapshot(status)
		holdSPIFFE(t, store)
		installAgentLists(&pb.TokenBindingTable{SuspendedAgentApps: []uint32{id}, AgentStatusSet: true})
		refused(auth(store), authidentity.ErrAgentSuspended, status)
		installAgentLists(&pb.TokenBindingTable{AgentStatusSet: true})
		refused(auth(store), deleted, status+", then deleted")
	}

	// Restarted without the control plane: the last list sent.
	ForgetAgents()
	snapshot(models.AgentStatusActive)
	restart := func() *TokenBindingStore {
		t.Helper()
		s, err := NewTokenBindingStore(db)
		require.NoError(t, err)
		t.Cleanup(func() { s.Close() })
		return s
	}
	waitStored(t, store.lists)
	first := restart() // ForgetAgents has closed store
	refused(auth(first), authidentity.ErrInvalidToken, "the empty list is stored too")
	holdSPIFFE(t, first, live)
	waitStored(t, first.lists)
	again := restart()
	require.NoError(t, auth(again))
	assert.Equal(t, first.SPIFFEBindingsHash(), again.SPIFFEBindingsHash())

	// A list that cannot be read: nobody knows who is live, until the next.
	require.NoError(t, db.Model(&database.HubList{}).Where("kind = ?", hubListSPIFFEBindings).Update("data", []byte("x")).Error)
	unread := restart()
	assert.ErrorIs(t, auth(unread), coresvc.ErrCredentialCheckUnavailable, "answered with 503")
	assert.Empty(t, unread.SPIFFEBindingsHash(), "the edge asks at the next heartbeat")
	holdSPIFFE(t, unread, live)
	require.NoError(t, auth(unread))
	waitStored(t, unread.lists)
	require.NoError(t, auth(restart()), "stored again")

	// The agents cannot be read, the bindings can: the agent may be one the
	// snapshot does not have yet.
	require.NoError(t, db.Create(&database.HubList{Kind: hubListAgents, Hash: "x", StoredAt: time.Now(), Data: []byte("x")}).Error)
	for _, known := range []bool{true, false} {
		ForgetAgents()
		if known {
			snapshot(models.AgentStatusActive)
		}
		assert.ErrorIs(t, auth(restart()), coresvc.ErrCredentialCheckUnavailable, "in the snapshot: %v", known)
	}
	snapshot(models.AgentStatusSuspended)
	refused(auth(unread), authidentity.ErrAgentSuspended, "known to be suspended")
}

// A table that is accepted but cannot be stored is in use, and so are the
// bindings sent with it: a revocation does not wait for the disk.
func TestTokenBindingStore_SPIFFEBindingsOfATableNotStored(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.Migrate(db))
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(func() { store.Close() })
	live := []*pb.SPIFFEBinding{{SpiffeId: "spiffe://example.org/bot", AppId: 1}}
	holdSPIFFE(t, store, live...)
	require.NoError(t, db.Migrator().DropTable(&database.TokenBinding{}))
	require.NoError(t, store.Apply(&pb.TokenBindingTable{Full: true, Bindings: []*pb.TokenBinding{{IssuerId: 1, ClientId: "c", AppId: 1}}, SpiffeBindings: &pb.SPIFFEBindings{}}))
	_, ok := store.Lookup(1, "", "c")
	assert.True(t, ok)
	assert.False(t, settledNow(store.lists))
	assert.Equal(t, tokenbinding.SPIFFEBindingsHash(nil), store.SPIFFEBindingsHash())
}
