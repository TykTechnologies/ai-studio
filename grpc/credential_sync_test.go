//go:build !enterprise

package grpc

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/credhash"
	"github.com/TykTechnologies/midsommar/v2/pkg/credsync"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// pageStream is the server side of a SyncCredentials stream for a test.
type pageStream struct {
	grpc.ServerStream
	ctx   context.Context
	pages []*pb.CredentialSyncPage
}

func (s *pageStream) Context() context.Context { return s.ctx }
func (s *pageStream) Send(p *pb.CredentialSyncPage) error {
	s.pages = append(s.pages, p)
	return nil
}

// Credential sync is an Enterprise feature: without a registered handler
// (the Community edition) the RPC answers Unimplemented, which an edge
// takes to mean "stay on demand". A registered handler is given the call.
func TestSyncCredentials_UnimplementedWithoutAHandler(t *testing.T) {
	forEachClusterDB(t, func(t *testing.T, db *gorm.DB) {
		server, err := NewControlServer(&Config{GRPCHost: "localhost", AuthToken: "t", EncryptionKey: "0123456789abcdef0123456789abcdef"}, db)
		require.NoError(t, err)
		t.Cleanup(server.Stop)

		stream := &pageStream{ctx: context.Background()}
		err = server.SyncCredentials(&pb.CredentialSyncRequest{EdgeId: "e", HashVersion: "v1"}, stream)
		assert.Equal(t, codes.Unimplemented, status.Code(err))
		assert.Empty(t, stream.pages)

		credsync.Register(func(src credsync.Source, req *pb.CredentialSyncRequest, out grpc.ServerStreamingServer[pb.CredentialSyncPage]) error {
			assert.Same(t, server, src)
			return out.Send(&pb.CredentialSyncPage{Last: true, HashVersion: req.HashVersion})
		})
		t.Cleanup(func() { credsync.Register(nil) })
		require.NoError(t, server.SyncCredentials(&pb.CredentialSyncRequest{EdgeId: "e", HashVersion: "v1"}, stream))
		require.Len(t, stream.pages, 1)
		assert.True(t, stream.pages[0].Last)

		credsync.Register(nil)
		assert.Equal(t, codes.Unimplemented, status.Code(server.SyncCredentials(&pb.CredentialSyncRequest{}, stream)))
	})
}

// The namespace a handler serves is the registered edge's, whatever the
// request names; an empty edge ID and one with no registration are not
// registered, so the handler sends them nothing.
func TestRegisteredNamespace(t *testing.T) {
	forEachClusterDB(t, func(t *testing.T, db *gorm.DB) {
		server, err := NewControlServer(&Config{GRPCHost: "localhost", AuthToken: "t", EncryptionKey: "0123456789abcdef0123456789abcdef"}, db)
		require.NoError(t, err)
		t.Cleanup(server.Stop)
		require.NoError(t, db.Create(&models.EdgeInstance{EdgeID: "edge-a", Namespace: "ns-a", Status: models.EdgeStatusConnected}).Error)

		ns, registered, err := server.RegisteredNamespace("edge-a")
		require.NoError(t, err)
		assert.True(t, registered)
		assert.Equal(t, "ns-a", ns)
		for _, id := range []string{"", "never-registered"} {
			ns, registered, err := server.RegisteredNamespace(id)
			require.NoError(t, err)
			assert.False(t, registered, "edge %q", id)
			assert.Empty(t, ns)
		}
	})
}

// What a handler reads: credentials by id in pages, soft-deleted ones
// included, each with its live App loaded as ValidateToken loads it; and,
// with a time, only those whose credential or App changed at or after it.
func TestCredentialSyncRows_PostgresAndSQLite(t *testing.T) {
	forEachClusterDB(t, func(t *testing.T, db *gorm.DB) {
		t.Setenv("TYK_AI_SECRET_KEY", "credential-sync-rows-key")
		server, err := NewControlServer(&Config{GRPCHost: "localhost", AuthToken: "t", EncryptionKey: "0123456789abcdef0123456789abcdef"}, db)
		require.NoError(t, err)
		t.Cleanup(server.Stop)
		ctx := context.Background()
		owner := models.User{Email: "rows@example.com", Name: "Rows"}
		require.NoError(t, db.Create(&owner).Error)
		llm := models.LLM{Name: "rows-llm", Vendor: "openai", Active: true}
		require.NoError(t, db.Create(&llm).Error)

		old := time.Now().Add(-time.Hour)
		mk := func(name string) (*models.Credential, *models.App) {
			cred := &models.Credential{KeyID: "key-" + name, Secret: "secret-of-" + name, Active: true}
			require.NoError(t, cred.Create(db))
			app := &models.App{Name: name, UserID: owner.ID, CredentialID: cred.ID, IsActive: true}
			require.NoError(t, db.Create(app).Error)
			require.NoError(t, app.AddLLM(db, &llm))
			require.NoError(t, db.Model(&models.App{}).Where("id = ?", app.ID).UpdateColumn("updated_at", old).Error)
			require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", cred.ID).UpdateColumn("updated_at", old).Error)
			return cred, app
		}
		c1, a1 := mk("one")
		c2, _ := mk("two")
		c3, a3 := mk("three")
		c4, a4 := mk("four")
		orphan := &models.Credential{KeyID: "orphan", Secret: "secret-of-orphan"}
		require.NoError(t, orphan.Create(db))
		require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", orphan.ID).UpdateColumn("updated_at", old).Error)

		// Everything, two at a time.
		var all []credsync.Row
		var after uint
		for {
			page, err := server.CredentialSyncRows(ctx, after, 2, nil)
			require.NoError(t, err)
			if len(page) == 0 {
				break
			}
			require.LessOrEqual(t, len(page), 2)
			all = append(all, page...)
			after = page[len(page)-1].Credential.ID
		}
		require.Len(t, all, 5)
		assert.Equal(t, "secret-of-one", all[0].Credential.Secret, "the secret is read in plaintext, to be hashed for edges")
		assert.True(t, all[0].Hashable())
		require.NotNil(t, all[0].App)
		assert.Equal(t, a1.ID, all[0].App.ID)
		require.Len(t, all[0].App.LLMs, 1, "the App's LLMs are loaded for its AppConfig")
		assert.Nil(t, all[4].App, "a credential no App uses")
		require.NotNil(t, server.AppConfig(all[0].App))

		// Changes: a deactivated key, a deleted key, a deleted App, a
		// deactivated App. Credential two is untouched.
		cutoff := time.Now().Add(-time.Minute)
		require.NoError(t, c1.Deactivate(db))
		require.NoError(t, db.Delete(&models.Credential{}, c2.ID).Error)
		require.NoError(t, db.Delete(&models.App{}, a3.ID).Error)
		require.NoError(t, db.Model(&models.App{}).Where("id = ?", a4.ID).Update("is_active", false).Error)

		changed, err := server.CredentialSyncRows(ctx, 0, 100, &cutoff)
		require.NoError(t, err)
		byID := map[uint]credsync.Row{}
		for _, r := range changed {
			byID[r.Credential.ID] = r
		}
		require.Len(t, changed, 4, "the orphan did not change")
		assert.False(t, byID[c1.ID].Credential.Active)
		assert.True(t, byID[c2.ID].Credential.DeletedAt.Valid, "a soft-deleted credential is read, as deleted")
		assert.Nil(t, byID[c3.ID].App, "a deleted App is no App; its credential comes up because the App changed")
		require.NotNil(t, byID[c4.ID].App)
		assert.False(t, byID[c4.ID].App.IsActive)

		future := time.Now().Add(time.Minute)
		none, err := server.CredentialSyncRows(ctx, 0, 100, &future)
		require.NoError(t, err)
		assert.Empty(t, none)

		// The hash edges hold, under the key they share with the hub.
		hasher, err := server.EdgeCredentialHasher()
		require.NoError(t, err)
		want, err := credhash.New("0123456789abcdef0123456789abcdef")
		require.NoError(t, err)
		assert.Equal(t, want.Hash("secret-of-one"), hasher.Hash("secret-of-one"))
	})
}

// Personal project keys (midsommar-clean-uise.12) have no App: a row carries
// the user's default project and the namespaces of the user's project Apps,
// which decide the edges it goes to. A delta brings the key up again when
// one of those Apps or the user's default project changes.
func TestCredentialSyncRows_PersonalKeys_PostgresAndSQLite(t *testing.T) {
	forEachClusterDB(t, func(t *testing.T, db *gorm.DB) {
		t.Setenv("TYK_AI_SECRET_KEY", "credential-sync-rows-key")
		server, err := NewControlServer(&Config{GRPCHost: "localhost", AuthToken: "t", EncryptionKey: "0123456789abcdef0123456789abcdef"}, db)
		require.NoError(t, err)
		t.Cleanup(server.Stop)
		ctx := context.Background()
		old := time.Now().Add(-time.Hour)

		user := models.User{Email: "probe-personal-rows@tyk.io", Name: "Personal"}
		require.NoError(t, db.Create(&user).Error)
		other := models.User{Email: "probe-personal-other@tyk.io", Name: "Other"}
		require.NoError(t, db.Create(&other).Error)
		var pids []uint
		for _, code := range []string{"ENG-1", "OPS-1"} {
			p := models.Project{Name: code, BudgetCode: code, CodeKey: models.BudgetCodeKey(code)}
			require.NoError(t, db.Create(&p).Error)
			pids = append(pids, p.ID)
		}
		require.NoError(t, db.Model(&models.User{}).Where("id = ?", user.ID).
			UpdateColumns(map[string]interface{}{"default_project_id": pids[0], "updated_at": old}).Error)
		require.NoError(t, db.Model(&models.User{}).Where("id = ?", other.ID).UpdateColumn("updated_at", old).Error)

		member := func(name, ns string, project uint) *models.App {
			cred := &models.Credential{KeyID: "key-" + name, Secret: "secret-of-" + name, Active: true}
			require.NoError(t, cred.Create(db))
			pid := project
			app := &models.App{Name: name, UserID: user.ID, CredentialID: cred.ID, IsActive: true, Namespace: ns, ProjectID: &pid}
			require.NoError(t, db.Create(app).Error)
			require.NoError(t, db.Model(&models.App{}).Where("id = ?", app.ID).UpdateColumn("updated_at", old).Error)
			require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", cred.ID).UpdateColumn("updated_at", old).Error)
			return app
		}
		eu := member("eu-member", "eu", pids[0])
		member("us-member", "us", pids[1])
		// The user's App outside any project does not make a namespace.
		plainKey := &models.Credential{KeyID: "key-plain", Secret: "secret-of-plain", Active: true}
		require.NoError(t, plainKey.Create(db))
		require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", plainKey.ID).UpdateColumn("updated_at", old).Error)
		plain := &models.App{Name: "plain", UserID: user.ID, CredentialID: plainKey.ID, IsActive: true, Namespace: "plain"}
		require.NoError(t, db.Create(plain).Error)
		require.NoError(t, db.Model(&models.App{}).Where("id = ?", plain.ID).UpdateColumn("updated_at", old).Error)

		uid, ouid := user.ID, other.ID
		key := &models.Credential{KeyID: "personal", Secret: "secret-of-personal", Active: true, Kind: models.CredentialKindPersonal, UserID: &uid}
		require.NoError(t, key.Create(db))
		lone := &models.Credential{KeyID: "lone", Secret: "secret-of-lone", Active: true, Kind: models.CredentialKindPersonal, UserID: &ouid}
		require.NoError(t, lone.Create(db))
		for _, id := range []uint{key.ID, lone.ID} {
			require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", id).UpdateColumn("updated_at", old).Error)
		}

		rows, err := server.CredentialSyncRows(ctx, 0, 100, nil)
		require.NoError(t, err)
		byID := map[uint]credsync.Row{}
		for _, r := range rows {
			byID[r.Credential.ID] = r
		}
		got := byID[key.ID]
		assert.Nil(t, got.App, "a personal key has no App")
		require.NotNil(t, got.DefaultProjectID)
		assert.Equal(t, pids[0], *got.DefaultProjectID)
		assert.ElementsMatch(t, []string{"eu", "us"}, got.MemberNamespaces)
		assert.Nil(t, byID[lone.ID].DefaultProjectID)
		assert.Empty(t, byID[lone.ID].MemberNamespaces, "a user with no project Apps: no edge gets the key")

		// Nothing changed since the cutoff: no rows.
		cutoff := time.Now().Add(-time.Minute)
		changed, err := server.CredentialSyncRows(ctx, 0, 100, &cutoff)
		require.NoError(t, err)
		assert.Empty(t, changed)

		// A member App changing brings the key up again (and that App's own key).
		require.NoError(t, db.Model(&models.App{}).Where("id = ?", eu.ID).Update("is_active", false).Error)
		changed, err = server.CredentialSyncRows(ctx, 0, 100, &cutoff)
		require.NoError(t, err)
		ids := []uint{}
		for _, r := range changed {
			ids = append(ids, r.Credential.ID)
		}
		assert.Contains(t, ids, key.ID)
		assert.NotContains(t, ids, lone.ID)

		// So does the user's default project changing.
		require.NoError(t, db.Model(&models.App{}).Where("id = ?", eu.ID).UpdateColumn("updated_at", old).Error)
		require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", eu.CredentialID).UpdateColumn("updated_at", old).Error)
		require.NoError(t, db.Model(&models.User{}).Where("id = ?", user.ID).Update("default_project_id", pids[1]).Error)
		changed, err = server.CredentialSyncRows(ctx, 0, 100, &cutoff)
		require.NoError(t, err)
		require.Len(t, changed, 1)
		assert.Equal(t, key.ID, changed[0].Credential.ID)
		require.NotNil(t, changed[0].DefaultProjectID)
		assert.Equal(t, pids[1], *changed[0].DefaultProjectID)
	})
}
