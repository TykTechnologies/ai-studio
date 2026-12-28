package models

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// appKindDBs runs fn on an InitModels database: SQLite, and with
// DATABASE_URL Postgres in a schema of its own.
func appKindDBs(t *testing.T, fn func(t *testing.T, db *gorm.DB)) {
	cfg := &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)}
	t.Run("sqlite", func(t *testing.T) {
		db := openPrivateMemoryDB(t, cfg)
		require.NoError(t, InitModels(db))
		fn(t, db)
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("DATABASE_URL")
		if dsn == "" {
			t.Skip("DATABASE_URL not set")
		}
		admin, err := gorm.Open(postgres.Open(dsn), cfg)
		require.NoError(t, err)
		schema := fmt.Sprintf("app_kind_%d", time.Now().UnixNano())
		require.NoError(t, admin.Exec("CREATE SCHEMA "+schema).Error)
		t.Cleanup(func() {
			admin.Exec("DROP SCHEMA " + schema + " CASCADE")
			if sqlDB, err := admin.DB(); err == nil {
				sqlDB.Close()
			}
		})
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		db, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+schema), cfg)
		require.NoError(t, err)
		t.Cleanup(func() {
			if sqlDB, err := db.DB(); err == nil {
				sqlDB.Close()
			}
		})
		require.NoError(t, InitModels(db))
		fn(t, db)
	})
}

// Existing Apps and member Apps keep reading and behaving as before; an
// older build's member App (kind left at its default) becomes
// project_member at the next start, and an installation whose App held one
// binding (the old unique index) can give an App a second one after the
// upgrade (TAS-118).
func TestAppKinds_UpgradeKeepsExistingApps(t *testing.T) {
	appKindDBs(t, func(t *testing.T, db *gorm.DB) {
		pid := uint(4)
		plain := &App{Name: "plain", UserID: 1}
		member := &App{Name: "member", UserID: 2, ProjectID: &pid, ManagedByProject: true}
		require.NoError(t, plain.Create(db))
		require.NoError(t, member.Create(db))
		assert.Equal(t, AppKindApp, plain.Kind)
		assert.Equal(t, AppOwnerUser, plain.OwnerType)
		assert.Equal(t, AppKindProjectMember, member.Kind)
		assert.Empty(t, plain.AgentStatus)

		// What an older build leaves: a member App of the default kind, a
		// binding without a kind, and the one-binding-per-App index.
		require.NoError(t, db.Exec("UPDATE apps SET kind = 'app' WHERE id = ?", member.ID).Error)
		require.NoError(t, db.Exec("DROP INDEX IF EXISTS idx_app_token_bindings_one_client").Error)
		require.NoError(t, db.Exec("CREATE UNIQUE INDEX idx_app_token_bindings_app_id ON app_token_bindings (app_id)").Error)
		require.NoError(t, db.Exec("INSERT INTO app_token_bindings (created_at, updated_at, app_id, issuer_id, tenant_id, client_id, approval_status, auto_provisioned) VALUES (?, ?, ?, 1, 't', 'c', 'approved', false)",
			time.Now(), time.Now(), plain.ID).Error)

		require.NoError(t, InitModels(db))

		var got App
		require.NoError(t, db.First(&got, member.ID).Error)
		assert.Equal(t, AppKindProjectMember, got.Kind)
		assert.True(t, got.ManagedByProject)
		var gotPlain App
		require.NoError(t, db.First(&gotPlain, plain.ID).Error)
		assert.Equal(t, AppKindApp, gotPlain.Kind)

		b, err := GetAppTokenBinding(db, plain.ID)
		require.NoError(t, err)
		assert.Equal(t, AppBindingTokenClient, b.Kind, "an existing binding is a token client")
		require.NoError(t, CreateAppBinding(db, &AppTokenBinding{AppID: plain.ID, Kind: AppBindingSPIFFE, ClientID: "spiffe://example.org/agent"}))
		bs, err := ListAppBindings(db, plain.ID)
		require.NoError(t, err)
		assert.Len(t, bs, 2, "the old one-binding index is gone")
	})
}

// A binding resolves to one App: the same identity cannot be bound twice,
// to the same App or another; an App holds one token_client binding but
// several of other kinds; App.Delete removes them all (SQLite and Postgres).
func TestAppBindings_Uniqueness(t *testing.T) {
	appKindDBs(t, func(t *testing.T, db *gorm.DB) {
		a := &App{Name: "agent-a", UserID: 1, Kind: AppKindAgent}
		b := &App{Name: "agent-b", UserID: 1, Kind: AppKindAgent}
		require.NoError(t, a.Create(db))
		require.NoError(t, b.Create(db))
		assert.Equal(t, AgentStatusActive, a.AgentStatus)

		bind := func(app uint, kind string, issuer uint, value string) error {
			b := &AppTokenBinding{AppID: app, Kind: kind, IssuerID: issuer, ClientID: value}
			if issuer != 0 {
				b.TenantID = "tenant"
			}
			return CreateAppBinding(db, b)
		}
		require.NoError(t, bind(a.ID, AppBindingTokenClient, 1, "client-1"))
		require.NoError(t, bind(a.ID, AppBindingTokenSubject, 1, "client-1"), "the same value under another kind is another identity")
		require.NoError(t, bind(a.ID, AppBindingSPIFFE, 0, "spiffe://example.org/a"))
		require.NoError(t, bind(a.ID, AppBindingCIMD, 0, "https://agent.example.org/client.json"))

		assert.ErrorIs(t, bind(b.ID, AppBindingTokenClient, 1, "client-1"), ErrBindingTaken, "another App")
		assert.ErrorIs(t, bind(a.ID, AppBindingSPIFFE, 0, "spiffe://example.org/a"), ErrBindingTaken, "the same App")
		assert.ErrorIs(t, bind(a.ID, AppBindingTokenClient, 1, "client-2"), ErrBindingTaken, "one token client per App")
		require.NoError(t, bind(b.ID, AppBindingTokenClient, 1, "client-2"))

		// The database enforces it too, without the model's checks.
		err := db.Create(&AppTokenBinding{AppID: b.ID, Kind: AppBindingSPIFFE, ClientID: "spiffe://example.org/a", ApprovalStatus: TokenBindingApproved}).Error
		assert.True(t, IsUniqueViolation(err), "a binding resolves to one App: %v", err)
		err = db.Create(&AppTokenBinding{AppID: a.ID, Kind: AppBindingTokenClient, IssuerID: 1, ClientID: "client-3", ApprovalStatus: TokenBindingApproved}).Error
		assert.True(t, IsUniqueViolation(err), "one token client per App: %v", err)

		found, err := FindAppBinding(db, AppBindingSPIFFE, 0, "", "spiffe://example.org/a")
		require.NoError(t, err)
		assert.Equal(t, a.ID, found.AppID)

		require.NoError(t, a.Delete(db))
		bs, err := ListAppBindings(db, a.ID)
		require.NoError(t, err)
		assert.Empty(t, bs)
		require.NoError(t, bind(b.ID, AppBindingSPIFFE, 0, "spiffe://example.org/a"), "a deleted App's identities are free")
	})
}

func TestAppBindings_Validation(t *testing.T) {
	for _, tc := range []struct {
		name string
		b    AppTokenBinding
		ok   bool
	}{
		{"token client", AppTokenBinding{Kind: AppBindingTokenClient, IssuerID: 1, TenantID: "t", ClientID: "c"}, true},
		{"token client without issuer", AppTokenBinding{Kind: AppBindingTokenClient, TenantID: "t", ClientID: "c"}, false},
		{"token client without tenant", AppTokenBinding{Kind: AppBindingTokenClient, IssuerID: 1, ClientID: "c"}, false},
		{"token client with a blank tenant", AppTokenBinding{Kind: AppBindingTokenClient, IssuerID: 1, TenantID: "  ", ClientID: "c"}, false},
		{"token subject", AppTokenBinding{Kind: AppBindingTokenSubject, IssuerID: 1, TenantID: "t", ClientID: "s"}, true},
		{"token subject without tenant", AppTokenBinding{Kind: AppBindingTokenSubject, IssuerID: 1, ClientID: "s"}, false},
		{"entra agent", AppTokenBinding{Kind: AppBindingEntraAgent, IssuerID: 1, TenantID: "t", ClientID: "o"}, true},
		{"entra agent with a blank tenant", AppTokenBinding{Kind: AppBindingEntraAgent, IssuerID: 1, TenantID: " ", ClientID: "o"}, false},
		{"key", AppTokenBinding{Kind: AppBindingKey, ClientID: "12"}, true},
		{"key not an id", AppTokenBinding{Kind: AppBindingKey, ClientID: "sk-abc"}, false},
		{"key with issuer", AppTokenBinding{Kind: AppBindingKey, IssuerID: 1, ClientID: "12"}, false},
		{"oauth client", AppTokenBinding{Kind: AppBindingOAuthClient, ClientID: "mcp-client"}, true},
		{"cimd", AppTokenBinding{Kind: AppBindingCIMD, ClientID: "https://a.example/c.json"}, true},
		{"cimd http", AppTokenBinding{Kind: AppBindingCIMD, ClientID: "http://a.example/c.json"}, false},
		{"spiffe", AppTokenBinding{Kind: AppBindingSPIFFE, ClientID: "spiffe://td/ns/agent"}, true},
		{"spiffe wrong scheme", AppTokenBinding{Kind: AppBindingSPIFFE, ClientID: "https://td/agent"}, false},
		// znqr.201: the SPIFFE ID specification (tokenauth.ParseSPIFFEID).
		{"spiffe empty segment", AppTokenBinding{Kind: AppBindingSPIFFE, ClientID: "spiffe://td/a//b"}, false},
		{"spiffe dot segment", AppTokenBinding{Kind: AppBindingSPIFFE, ClientID: "spiffe://td/a/./b"}, false},
		{"spiffe dot-dot segment", AppTokenBinding{Kind: AppBindingSPIFFE, ClientID: "spiffe://td/../x"}, false},
		{"spiffe percent-encoding", AppTokenBinding{Kind: AppBindingSPIFFE, ClientID: "spiffe://td/a%2Fb"}, false},
		{"spiffe space", AppTokenBinding{Kind: AppBindingSPIFFE, ClientID: "spiffe://td/a b"}, false},
		{"spiffe bare query", AppTokenBinding{Kind: AppBindingSPIFFE, ClientID: "spiffe://td/x?"}, false},
		{"spiffe fragment", AppTokenBinding{Kind: AppBindingSPIFFE, ClientID: "spiffe://td/x#f"}, false},
		{"spiffe upper-case trust domain", AppTokenBinding{Kind: AppBindingSPIFFE, ClientID: "spiffe://TD/x"}, false},
		{"spiffe no path", AppTokenBinding{Kind: AppBindingSPIFFE, ClientID: "spiffe://td"}, false},
		{"empty value", AppTokenBinding{Kind: AppBindingSPIFFE}, false},
		{"long value", AppTokenBinding{Kind: AppBindingOAuthClient, ClientID: strings.Repeat("x", 256)}, false},
		{"unknown kind", AppTokenBinding{Kind: "x509", ClientID: "v"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := NormalizeAppBinding(&tc.b)
			if tc.ok {
				assert.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, ErrInvalidBinding)
			}
		})
	}
}

func TestNormalizeAppBinding_MessageNamesKind(t *testing.T) {
	for want, b := range map[string]AppTokenBinding{
		"an entra_agent binding needs a tenant ID":        {Kind: AppBindingEntraAgent, IssuerID: 1, ClientID: "v"},
		"an entra_agent binding needs a token issuer":     {Kind: AppBindingEntraAgent, TenantID: "t", ClientID: "v"},
		"a token_subject binding needs a tenant ID":       {Kind: AppBindingTokenSubject, IssuerID: 1, ClientID: "v"},
		"an oauth_client binding has no issuer or tenant": {Kind: AppBindingOAuthClient, IssuerID: 1, ClientID: "v"},
		"a cimd binding has no issuer or tenant":          {Kind: AppBindingCIMD, IssuerID: 1, ClientID: "https://client.example/metadata"},
	} {
		assert.ErrorContains(t, NormalizeAppBinding(&b), ": "+want)
	}
}

// Kind and owner are set on insert and never change; agent fields belong to
// agent Apps; suspended and active swap, revoked is final.
func TestAppKinds_RulesAndStatus(t *testing.T) {
	db := teamTestDB(t)
	pid := uint(9)
	for name, app := range map[string]*App{
		"unknown kind":            {Name: "x", Kind: "robot"},
		"member kind by hand":     {Name: "x", Kind: AppKindProjectMember},
		"agent fields on an app":  {Name: "x", AgentType: "coding"},
		"project owner on an app": {Name: "x", OwnerType: AppOwnerProject, ProjectID: &pid},
		"project owner, no pin":   {Name: "x", Kind: AppKindAgent, OwnerType: AppOwnerProject},
		"bad assurance":           {Name: "x", Kind: AppKindAgent, MinAssurance: "high"},
	} {
		assert.ErrorIs(t, db.Create(app).Error, ErrInvalidAppKind, name)
	}

	agent := &App{Name: "coder", UserID: 1, Kind: AppKindAgent, AgentType: "coding", MinAssurance: "jwt", OwnerType: AppOwnerProject, ProjectID: &pid}
	require.NoError(t, agent.Create(db))
	assert.ErrorIs(t, SetAppProject(db, agent.ID, nil), ErrProjectOwnedAgent)

	// A struct update cannot change the kind or owner.
	agent.Kind, agent.OwnerType = AppKindApp, AppOwnerUser
	agent.AgentStatus = AgentStatusRevoked
	require.NoError(t, agent.Update(db))
	var got App
	require.NoError(t, db.First(&got, agent.ID).Error)
	assert.Equal(t, AppKindAgent, got.Kind)
	assert.Equal(t, AppOwnerProject, got.OwnerType)
	assert.Equal(t, AgentStatusActive, got.AgentStatus, "only SetAgentStatus writes the status")

	// The status moves updated_at (e3gb): incremental credential sync
	// reads Apps changed since its watermark.
	past := time.Now().Add(-time.Hour)
	require.NoError(t, db.Model(&App{}).Where("id = ?", agent.ID).UpdateColumn("updated_at", past).Error)
	require.NoError(t, SetAgentStatus(db, agent.ID, AgentStatusSuspended))
	var suspended App
	require.NoError(t, db.First(&suspended, agent.ID).Error)
	assert.False(t, suspended.AgentUsable())
	assert.True(t, suspended.UpdatedAt.After(past.Add(time.Minute)), "SetAgentStatus moves updated_at")
	require.NoError(t, SetAgentStatus(db, agent.ID, AgentStatusActive))
	require.NoError(t, SetAgentStatus(db, agent.ID, AgentStatusRevoked))
	assert.ErrorIs(t, SetAgentStatus(db, agent.ID, AgentStatusActive), ErrAgentRevoked)
	assert.ErrorIs(t, SetAgentStatus(db, agent.ID, "paused"), ErrInvalidAppKind)

	plain := &App{Name: "plain", UserID: 1}
	require.NoError(t, plain.Create(db))
	assert.True(t, plain.AgentUsable())
	assert.ErrorIs(t, SetAgentStatus(db, plain.ID, AgentStatusSuspended), ErrInvalidAppKind)
}

// An App its project owns records its creator in UserID but has no user
// owner: OwnedBy is false for everyone, and UserOwnedApps leaves it out.
func TestAppOwnerUserID(t *testing.T) {
	pid := uint(3)
	own := &App{UserID: 7}
	agent := &App{UserID: 7, Kind: AppKindAgent, OwnerType: AppOwnerProject, ProjectID: &pid}
	assert.Equal(t, uint(7), own.OwnerUserID())
	assert.True(t, own.OwnedBy(7))
	assert.False(t, own.OwnedBy(8))
	assert.Equal(t, uint(0), agent.OwnerUserID())
	assert.False(t, agent.OwnedBy(7))
	assert.False(t, agent.OwnedBy(0))
	assert.False(t, (&App{}).OwnedBy(0), "user 0 owns nothing")
}
