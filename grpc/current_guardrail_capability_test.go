package grpc

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// capabilityHub is a control server with one App attested read_only, one
// approved exception that needs it, and a tool the App does not have.
type capabilityHub struct {
	server *ControlServer
	db     *gorm.DB
	app    models.App
	tool   models.Tool
}

// callbackServer is setupTestServer for a test that registers gorm callbacks:
// the budget sync is stopped, since it queries the same DB, and registering a
// callback while a query runs is a data race.
func callbackServer(t *testing.T) (*ControlServer, *gorm.DB) {
	t.Helper()
	server, db := setupTestServer(t, nil)
	server.budgetSyncService.Stop()
	return server, db
}

func newCapabilityHub(t *testing.T) *capabilityHub {
	t.Helper()
	server, db := callbackServer(t)
	cred := &models.Credential{KeyID: "key", Secret: "secret-of-app", Active: true}
	require.NoError(t, cred.Create(db))
	h := &capabilityHub{server: server, db: db,
		app:  models.App{Name: "bot", CredentialID: cred.ID, IsActive: true, GuardrailCapability: "read_only"},
		tool: models.Tool{Name: "Merge", Slug: "merge", ToolType: models.ToolTypeREST, Active: true}}
	require.NoError(t, db.Create(&h.app).Error)
	require.NoError(t, db.Create(&h.tool).Error)
	filter := guardrailFilter(t, db, "")
	createGuardrailException(t, db, h.app.ID, filter.ID, "text_user", "log", models.GuardrailExceptionApproved)

	user := &models.User{Email: "u@example.test", Name: "U"}
	require.NoError(t, db.Create(user).Error)
	require.NoError(t, db.Model(&h.app).UpdateColumn("user_id", user.ID).Error)
	require.NoError(t, db.Create(&models.OAuthClient{ClientID: "client", ClientName: "c", UserID: &user.ID}).Error)
	require.NoError(t, db.Create(&models.AccessToken{Token: models.HashOAuthSecret("access-token"), ClientID: "client", UserID: user.ID,
		AppID: &h.app.ID, ExpiresAt: time.Now().Add(time.Hour)}).Error)
	return h
}

// addTool is what a change by someone who is not a full administrator commits.
func (h *capabilityHub) addTool(t *testing.T) {
	require.NoError(t, h.db.Exec("INSERT INTO app_tools (app_id, tool_id) VALUES (?, ?)", h.app.ID, h.tool.ID).Error)
	h.setCapability(t, "")
}

func (h *capabilityHub) setCapability(t *testing.T, c string) {
	require.NoError(t, h.db.Exec("UPDATE apps SET guardrail_capability = ? WHERE id = ?", c, h.app.ID).Error)
}

// beforeQueryOf runs do once, before the next query of table.
func (h *capabilityHub) beforeQueryOf(t *testing.T, table string, do func()) (ran func() bool) {
	t.Helper()
	done := false
	name := "test:before_" + table
	require.NoError(t, h.db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if !done && tx.Statement.Table == table {
			done = true
			do()
		}
	}))
	t.Cleanup(func() { _ = h.db.Callback().Query().Remove(name) })
	return func() bool { return done }
}

// isCapabilityReread tells the query of SettleAppGuardrailCapabilities.
func isCapabilityReread(tx *gorm.DB) bool {
	return slices.Equal(tx.Statement.Selects, []string{"id", "guardrail_capability"})
}

// deliveries are the ways an App reaches an edge.
func (h *capabilityHub) deliveries(t *testing.T) map[string]func() *pb.AppConfig {
	return map[string]func() *pb.AppConfig{
		"key validation": func() *pb.AppConfig {
			r, err := h.server.ValidateToken(tokenCtx(h.server, "edge"), &pb.TokenValidationRequest{Token: "secret-of-app", EdgeId: "edge-001", EdgeNamespace: "edge"})
			require.NoError(t, err)
			return r.App
		},
		"App refresh and token clients": func() *pb.AppConfig {
			r, err := h.server.readyApp(uint32(h.app.ID))
			require.NoError(t, err)
			return r.App
		},
		"credential sync": func() *pb.AppConfig {
			rows, err := h.server.CredentialSyncRows(context.Background(), 0, 100, nil)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			return h.server.AppConfig(rows[0].App)
		},
		"snapshot": func() *pb.AppConfig {
			snap, err := h.server.getConfigurationSnapshot("default")
			require.NoError(t, err)
			require.Len(t, snap.Apps, 1)
			return snap.Apps[0]
		},
	}
}

var deliveryNames = []string{"key validation", "App refresh and token clients", "credential sync", "snapshot"}

// Every App an edge is sent has its current capability, as the floors apply
// it: never empty, which would be an older control plane's answer.
func TestCurrentGuardrailCapability_ComesWithEveryApp(t *testing.T) {
	h := newCapabilityHub(t)
	for stored, want := range map[string]string{"read_only": "read_only", "read_tools": "read_tools", "acting": "acting", "": "acting"} {
		h.setCapability(t, stored)
		for name, get := range h.deliveries(t) {
			got := get()
			require.NotNil(t, got, name)
			assert.Equal(t, want, got.CurrentGuardrailCapability, "%s, stored %q", name, stored)
		}
	}
}

// A tool added between the read of the App's row and that of its tools goes
// out with the capability it cleared, not the one that was read with the row.
func TestCurrentGuardrailCapability_NewGrantNeverWithTheOldOne(t *testing.T) {
	for _, name := range deliveryNames {
		t.Run(name, func(t *testing.T) {
			h := newCapabilityHub(t)
			ran := h.beforeQueryOf(t, "app_tools", func() { h.addTool(t) })
			got := h.deliveries(t)[name]()
			require.True(t, ran())
			require.Equal(t, []uint32{uint32(h.tool.ID)}, got.ToolIds, "the new grant was read")
			assert.Equal(t, "acting", got.CurrentGuardrailCapability)
		})
	}
}

// Everything the snapshot says about a capability is what was read after the
// last grant: here a plugin resource, which is read after the App and its tools.
func TestSnapshot_CapabilityReadAfterEveryGrant(t *testing.T) {
	h := newCapabilityHub(t)
	before, err := h.server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	require.Len(t, before.GuardrailExceptions, 1)
	require.Len(t, before.GuardrailCapabilities, 1)

	prt := &models.PluginResourceType{PluginID: 1, Slug: "kb", Name: "KB", AccessGrantedViaApp: true}
	require.NoError(t, h.db.Create(prt).Error)
	ran := h.beforeQueryOf(t, "app_plugin_resources", func() {
		require.NoError(t, h.db.Exec("INSERT INTO app_plugin_resources (app_id, plugin_resource_type_id, instance_id) VALUES (?, ?, 'kb-1')", h.app.ID, prt.ID).Error)
		h.setCapability(t, "")
	})
	snap, err := h.server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	require.True(t, ran())
	require.Len(t, snap.Apps[0].PluginResources, 1, "the new grant was read")
	assert.Equal(t, "acting", snap.Apps[0].CurrentGuardrailCapability)
	assert.Empty(t, snap.Apps[0].GuardrailCapability)
	assert.Empty(t, snap.GuardrailCapabilities)
	assert.Empty(t, snap.GuardrailExceptions, "outside the floor now")
}

// A capability relaxed while the App is read does not go out with the grants
// it may not have been attested for.
func TestCurrentGuardrailCapability_NotRelaxedByTheSecondRead(t *testing.T) {
	for _, name := range deliveryNames {
		t.Run(name, func(t *testing.T) {
			h := newCapabilityHub(t)
			h.setCapability(t, "read_tools")
			ran := h.beforeQueryOf(t, "app_tools", func() { h.setCapability(t, "read_only") })
			got := h.deliveries(t)[name]()
			require.True(t, ran())
			assert.Equal(t, "read_tools", got.CurrentGuardrailCapability)
		})
	}
}

// If the capability cannot be read again the App goes out as unattested.
func TestCurrentGuardrailCapability_FailedReadIsActing(t *testing.T) {
	h := newCapabilityHub(t)
	require.NoError(t, h.db.Callback().Query().Before("gorm:query").Register("test:fail_reread", func(tx *gorm.DB) {
		if isCapabilityReread(tx) {
			_ = tx.AddError(errors.New("injected read failure"))
		}
	}))
	for name, get := range h.deliveries(t) {
		got := get()
		require.NotNil(t, got, name)
		assert.Equal(t, "acting", got.CurrentGuardrailCapability, name)
	}
	snap, err := h.server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.Empty(t, snap.GuardrailCapabilities)
	assert.Empty(t, snap.GuardrailExceptions)
}

// The access token's answer goes the same way.
func TestCurrentGuardrailCapability_ComesWithAnAccessToken(t *testing.T) {
	h := newCapabilityHub(t)
	ran := h.beforeQueryOf(t, "app_tools", func() { h.addTool(t) })
	r, err := h.server.ValidateAccessToken(tokenCtx(h.server, "edge"), &pb.AccessTokenValidationRequest{TokenHash: edgeHash("access-token"), EdgeId: "edge-001", EdgeNamespace: "edge"})
	require.NoError(t, err)
	require.True(t, r.Valid, r.ErrorMessage)
	require.True(t, ran())
	require.Len(t, r.App.ToolIds, 1)
	assert.Equal(t, "acting", r.App.CurrentGuardrailCapability)
	assert.True(t, r.App.SettingsComplete)
}

// A page of the credential sync reads the capabilities of its Apps at once,
// and only those attested below acting.
func TestCredentialSync_OneCapabilityReadPerPage(t *testing.T) {
	server, db := callbackServer(t)
	want := map[string]string{}
	for i, c := range []string{"read_only", "read_tools", "read_only", "acting", ""} {
		cred := &models.Credential{KeyID: "key-" + string(rune('a'+i)), Secret: "secret-" + string(rune('a'+i)), Active: true}
		require.NoError(t, cred.Create(db))
		app := models.App{Name: "app-" + string(rune('a'+i)), CredentialID: cred.ID, IsActive: true, GuardrailCapability: c}
		require.NoError(t, db.Create(&app).Error)
		want[app.Name] = c
		if c == "" {
			want[app.Name] = "acting"
		}
	}
	reads := 0
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:count_rereads", func(tx *gorm.DB) {
		if isCapabilityReread(tx) {
			reads++
		}
	}))
	rows, err := server.CredentialSyncRows(context.Background(), 0, 100, nil)
	require.NoError(t, err)
	require.Len(t, rows, len(want))
	for _, r := range rows {
		assert.Equal(t, want[r.App.Name], server.AppConfig(r.App).CurrentGuardrailCapability, r.App.Name)
	}
	assert.Equal(t, 1, reads)
}

// The App's current capability travels outside the checksum: only the pushed
// list makes an edge Pending.
func TestSnapshotChecksum_LeavesOutTheCurrentCapability(t *testing.T) {
	h := newCapabilityHub(t)
	snap, err := h.server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	before, err := computeSnapshotChecksum(snap, nil)
	require.NoError(t, err)
	snap.Apps[0].CurrentGuardrailCapability = "acting"
	after, err := computeSnapshotChecksum(snap, nil)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	snap.GuardrailCapabilities[0].Capability = "acting"
	after, err = computeSnapshotChecksum(snap, nil)
	require.NoError(t, err)
	assert.NotEqual(t, before, after)
}

// Every App sent for a credential has its plugin resources, says that it does,
// and has the capability read after them. One whose plugin resources cannot be
// read is not sent: it would lose them on the edge.
func TestAppSettings_ComeWithEveryAppSentOnDemand(t *testing.T) {
	for _, name := range deliveryNames[:3] { // the snapshot says nothing: it always has them
		t.Run(name, func(t *testing.T) {
			h := newCapabilityHub(t)
			h.server.budgetSyncService.Stop() // its queries race with registering a callback
			got := h.deliveries(t)[name]()
			assert.True(t, got.SettingsComplete, "with none too")
			assert.Empty(t, got.PluginResources)

			prt := &models.PluginResourceType{PluginID: 1, Slug: "kb", Name: "KB", AccessGrantedViaApp: true}
			require.NoError(t, h.db.Create(prt).Error)
			ran := h.beforeQueryOf(t, "app_plugin_resources", func() {
				require.NoError(t, h.db.Exec("INSERT INTO app_plugin_resources (app_id, plugin_resource_type_id, instance_id) VALUES (?, ?, 'kb-1')", h.app.ID, prt.ID).Error)
				h.setCapability(t, "")
			})
			got = h.deliveries(t)[name]()
			require.True(t, ran())
			assert.True(t, got.SettingsComplete)
			require.Len(t, got.PluginResources, 1)
			assert.Equal(t, []string{"kb-1"}, got.PluginResources[0].InstanceIds)
			assert.Equal(t, "acting", got.CurrentGuardrailCapability)
		})
	}
	h := newCapabilityHub(t)
	h.server.budgetSyncService.Stop()
	require.NoError(t, h.db.Callback().Query().Before("gorm:query").Register("test:fail_resources", func(tx *gorm.DB) {
		if tx.Statement.Table == "app_plugin_resources" {
			_ = tx.AddError(errors.New("injected read failure"))
		}
	}))
	_, err := h.server.ValidateToken(tokenCtx(h.server, "edge"), &pb.TokenValidationRequest{Token: "secret-of-app", EdgeId: "edge-001", EdgeNamespace: "edge"})
	assert.Error(t, err)
	_, err = h.server.readyApp(uint32(h.app.ID))
	assert.Error(t, err)
	_, err = h.server.CredentialSyncRows(context.Background(), 0, 100, nil)
	assert.Error(t, err)
}
