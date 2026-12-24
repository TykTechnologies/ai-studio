package grpc

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/credhash"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// edgeTable is the table an edge holds after applying what was sent on its
// stream, in order.
func edgeTable(t *testing.T, stream *fakeEdgeStream) tokenbinding.Table {
	t.Helper()
	var table tokenbinding.Table
	hash := ""
	for _, msg := range tokenBindingMessages(stream) {
		next, err := tokenbinding.Apply(table, hash, msg)
		require.NoError(t, err)
		table, hash = next, msg.Hash
	}
	return table
}

// Revocation (TAS-51): whatever stops an App key also takes the App's
// client out of the binding table of every connected edge, within the push
// debounce (about a second), through the service calls the API makes.
func TestTokenBindingRevocation_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		testTokenBindingRevocation(t, tokenAuthServer(t, db), db)
	})
}

func testTokenBindingRevocation(t *testing.T, server *ControlServer, db *gorm.DB) {
	t.Cleanup(server.Stop)
	server.pushReadyGrace = 0
	services.SetEdgeCredentialHasher(testEncryptionKey)
	t.Cleanup(func() { services.SetEdgeCredentialHasher("") })
	svc := services.NewService(db)
	svc.SetEventBus(server.GetEventBus())

	var credMu sync.Mutex
	var credChanges []string
	server.GetEventBus().Subscribe(eventbridge.CredentialChangedTopic, func(ev eventbridge.Event) {
		var c eventbridge.CredentialChanged
		if err := json.Unmarshal(ev.Payload, &c); err == nil {
			credMu.Lock()
			credChanges = append(credChanges, c.Hash)
			credMu.Unlock()
		}
	})

	issuer := bindingIssuer(t, db)
	other := &models.TokenIssuer{ID: 2, Name: "Other IdP", Slug: "other", IssuerURL: "https://other.example.com", Enabled: true}
	require.NoError(t, db.Create(other).Error)
	admin := &models.User{Email: "admin@example.test", Name: "Admin", IsAdmin: true}
	require.NoError(t, db.Create(admin).Error)

	// One App, owner and client per way of revoking.
	type bound struct {
		app   *models.App
		owner *models.User
		key   tokenbinding.Key
	}
	newBound := func(name string, issuerID uint) bound {
		owner := &models.User{Email: name + "@example.test", Name: name}
		require.NoError(t, db.Create(owner).Error)
		app := &models.App{Name: name, UserID: owner.ID, IsActive: true}
		require.NoError(t, app.Create(db))
		require.NoError(t, app.ActivateCredential(db))
		require.NoError(t, db.Create(&models.AppTokenBinding{AppID: app.ID, IssuerID: issuerID, TenantID: "t", ClientID: name, ApprovalStatus: models.TokenBindingApproved}).Error)
		return bound{app: app, owner: owner, key: tokenbinding.Key{IssuerID: uint32(issuerID), TenantID: "t", ClientID: name}}
	}
	emit := func(topic string) {
		svc.SystemEvents.EmitObjectEvent(topic, "test", "changed", 0, admin.ID, nil)
	}
	cases := []struct {
		name   string
		issuer uint
		revoke func(b bound)
		// restore undoes a switch-off: the client stays in the table,
		// marked off. nil: the client leaves the table.
		restore func(b bound)
	}{
		{"app deactivated", issuer.ID, func(b bound) {
			_, err := svc.SetAppActive(b.app.ID, false, admin.ID)
			require.NoError(t, err)
		}, func(b bound) {
			_, err := svc.SetAppActive(b.app.ID, true, admin.ID)
			require.NoError(t, err)
		}},
		{"credential deactivated", issuer.ID, func(b bound) {
			require.NoError(t, svc.DeactivateAppCredential(b.app.ID))
		}, func(b bound) {
			require.NoError(t, svc.ActivateAppCredential(b.app.ID))
		}},
		{"app deleted", issuer.ID, func(b bound) {
			require.NoError(t, svc.DeleteApp(b.app.ID))
		}, nil},
		{"owner disabled", issuer.ID, func(b bound) {
			_, err := svc.SetUserDisabled(admin.ID, b.owner.ID, true)
			require.NoError(t, err)
		}, func(b bound) {
			_, err := svc.SetUserDisabled(admin.ID, b.owner.ID, false)
			require.NoError(t, err)
			// Disabling the owner switched the key off as well.
			require.NoError(t, svc.ActivateAppCredential(b.app.ID))
		}},
		{"binding removed", issuer.ID, func(b bound) {
			require.NoError(t, models.DeleteAppTokenBinding(db, b.app.ID))
			emit(topicTokenBindingsChanged) // as the binding API does
		}, nil},
		{"issuer disabled", other.ID, func(bound) {
			require.NoError(t, db.Model(other).Update("enabled", false).Error)
			emit(topicTokenAuthChanged) // as the issuer API does
		}, nil},
		{"moved to another namespace", issuer.ID, func(b bound) {
			require.NoError(t, db.Model(b.app).Update("namespace", "eu").Error)
			svc.SystemEvents.EmitAppUpdated(b.app, b.app.ID, admin.ID)
		}, nil},
	}
	all := make([]bound, len(cases))
	for i, c := range cases {
		all[i] = newBound(fmt.Sprintf("client-%d", i), c.issuer)
	}

	// Two edges of the default namespace hold every client.
	one, stopOne := connect(t, server, "edge-1", "default")
	defer stopOne()
	two, stopTwo := connect(t, server, "edge-2", "default")
	defer stopTwo()
	for _, s := range []*fakeEdgeStream{one, two} {
		require.Eventually(t, func() bool { return len(tokenBindingMessages(s)) > 0 }, 5*time.Second, 10*time.Millisecond)
		require.Len(t, edgeTable(t, s), len(cases))
	}

	for i, c := range cases {
		b := all[i]
		start := time.Now()
		c.revoke(b)
		for _, s := range []*fakeEdgeStream{one, two} {
			require.Eventually(t, func() bool {
				got, held := edgeTable(t, s)[b.key]
				if c.restore != nil {
					return held && got.Off
				}
				return !held
			}, 3*time.Second, 10*time.Millisecond, "%s: the client is off, or leaves the table", c.name)
		}
		t.Logf("%s: revoked on both edges in %s", c.name, time.Since(start).Round(time.Millisecond))
		for _, s := range []*fakeEdgeStream{one, two} {
			on := 0
			for _, got := range edgeTable(t, s) {
				if !got.Off {
					on++
				}
			}
			assert.Equal(t, len(cases)-i-1, on, "%s: only that client is revoked", c.name)
		}
	}

	// Switched on again: the client is served again, as fast.
	for i, c := range cases {
		if c.restore == nil {
			continue
		}
		c.restore(all[i])
		for _, s := range []*fakeEdgeStream{one, two} {
			require.Eventually(t, func() bool {
				got, held := edgeTable(t, s)[all[i].key]
				return held && got == tokenbinding.Binding{AppID: uint32(all[i].app.ID)}
			}, 3*time.Second, 10*time.Millisecond, "%s: undone", c.name)
		}
	}

	// Disabling the owner also raised credential.changed for the App's key,
	// so edges drop it from their key cache at once.
	hasher, err := credhash.New(testEncryptionKey)
	require.NoError(t, err)
	var cred models.Credential
	require.NoError(t, db.First(&cred, all[3].app.CredentialID).Error)
	credMu.Lock()
	defer credMu.Unlock()
	assert.Contains(t, credChanges, hasher.Hash(cred.Secret), "owner disable raises credential.changed for the owned App's key")
}

// The edges' table marks a binding whose App's key would not be served as
// off (znqr.428): a credential that is not active (an App awaiting
// approval) or an owner who is disabled.
func TestLiveTokenBindingsFollowTheAppKey(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	bindingIssuer(t, db)
	owner := &models.User{Email: "owner@example.test", Name: "Owner"}
	require.NoError(t, db.Create(owner).Error)
	app := &models.App{Name: "a", UserID: owner.ID, IsActive: true}
	require.NoError(t, app.Create(db))
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: app.ID, IssuerID: 1, ClientID: "c", ApprovalStatus: models.TokenBindingApproved}).Error)
	live := func() bool {
		table, err := liveTokenBindings(db, models.DefaultNamespace)
		require.NoError(t, err)
		require.Len(t, table, 1, "approved: in the table, served or not")
		return !table[tokenbinding.Key{IssuerID: 1, ClientID: "c"}].Off
	}

	assert.False(t, live(), "credential not active yet")
	require.NoError(t, app.ActivateCredential(db))
	assert.True(t, live())
	require.NoError(t, models.SetDisabled(db, owner.ID, true))
	assert.False(t, live(), "owner disabled")
	require.NoError(t, models.SetDisabled(db, owner.ID, false))
	assert.True(t, live())
	require.NoError(t, db.Delete(owner).Error)
	assert.True(t, live(), "an orphaned App is served by its key, and so by its token")
	require.NoError(t, db.Model(&models.App{}).Where("id = ?", app.ID).Update("credential_id", 0).Error)
	assert.True(t, live(), "an App with no credential")
}
