package services

import (
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/guardrails/templates"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/studiodb"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type driftFixture struct {
	svc    *Service
	db     *gorm.DB
	app    *models.App
	llm    *models.LLM
	tool   *models.Tool
	tool2  *models.Tool
	ds     *models.Datasource
	admin  *models.User
	writer *models.User
}

// newDriftFixture builds an App attested read_only with one tool; guarded
// attaches a guardrail filter to its LLM.
func newDriftFixture(t *testing.T, guarded bool) *driftFixture {
	t.Helper()
	db := studiodb.Open(t)
	svc := NewService(db)
	svc.NotificationService = NewTestNotificationService(db)

	admin := &models.User{Email: "admin@test.com", Name: "Admin", IsAdmin: true, NotificationsEnabled: true, EmailVerified: true}
	require.NoError(t, admin.Create(db))
	writer := &models.User{Email: "dev@test.com", Name: "Dev", NotificationsEnabled: true, EmailVerified: true}
	require.NoError(t, writer.Create(db))

	llm := &models.LLM{Name: "gpt", Vendor: "openai", Active: true}
	require.NoError(t, db.Create(llm).Error)
	if guarded {
		filter := &models.Filter{Name: "Wolf", Kind: models.FilterKindGuardrail}
		require.NoError(t, db.Create(filter).Error)
		require.NoError(t, db.Model(llm).Association("Filters").Append(filter))
	}
	tool := &models.Tool{Name: "Repo", ToolType: models.ToolTypeREST}
	require.NoError(t, db.Create(tool).Error)
	tool2 := &models.Tool{Name: "Issues", ToolType: models.ToolTypeREST}
	require.NoError(t, db.Create(tool2).Error)
	ds := &models.Datasource{Name: "Docs"}
	require.NoError(t, db.Create(ds).Error)

	app := &models.App{Name: "Visor", UserID: writer.ID}
	require.NoError(t, app.Create(db))
	require.NoError(t, db.Model(app).Association("LLMs").Append(llm))
	require.NoError(t, db.Model(app).Association("Tools").Append(tool))
	_, err := svc.SetAppGuardrailCapability(app.ID, "read_only", admin.ID)
	require.NoError(t, err)

	return &driftFixture{svc: svc, db: db, app: app, llm: llm, tool: tool, tool2: tool2, ds: ds, admin: admin, writer: writer}
}

func (f *driftFixture) stored(t *testing.T) *models.App {
	t.Helper()
	a, err := f.svc.GetAppByID(f.app.ID)
	require.NoError(t, err)
	return a
}

func (f *driftFixture) resetNotifications(t *testing.T) []models.Notification {
	t.Helper()
	var n []models.Notification
	require.NoError(t, f.db.Where("notification_id LIKE ?", "guardrail_capability_reset_%").Find(&n).Error)
	return n
}

func TestCapabilityDrift_NonAdminToolChangeResetsVisibly(t *testing.T) {
	f := newDriftFixture(t, true)
	app, err := f.svc.AddToolToApp(f.app.ID, f.tool2.ID, WithCapabilityActor(f.writer.ID, false))
	require.NoError(t, err)
	assert.True(t, app.GuardrailCapabilityReset)
	assert.Equal(t, "", app.GuardrailCapability)

	got := f.stored(t)
	assert.Equal(t, "", got.GuardrailCapability)
	require.NotNil(t, got.GuardrailCapabilityResetBy)
	assert.Equal(t, f.writer.ID, *got.GuardrailCapabilityResetBy)
	assert.NotNil(t, got.GuardrailCapabilityResetAt)

	n := f.resetNotifications(t)
	require.Len(t, n, 1, "the full administrators are asked to re-attest")
	assert.Equal(t, f.admin.ID, n[0].UserID)
	assert.Equal(t, "/admin/apps/"+strconv.FormatUint(uint64(f.app.ID), 10), n[0].Link)

	// Attesting again clears the record of the reset.
	_, err = f.svc.SetAppGuardrailCapability(f.app.ID, "read_tools", f.admin.ID)
	require.NoError(t, err)
	got = f.stored(t)
	assert.Equal(t, "read_tools", got.GuardrailCapability)
	assert.Nil(t, got.GuardrailCapabilityResetBy)
	assert.Nil(t, got.GuardrailCapabilityResetAt)
}

// Security's probe (.41): AddToolToApp with no actor named (a plugin, any
// caller that does not say) must not keep the attestation.
func TestCapabilityDrift_UnnamedCallerResets(t *testing.T) {
	f := newDriftFixture(t, true)
	app, err := f.svc.AddToolToApp(f.app.ID, f.tool2.ID)
	require.NoError(t, err)
	assert.True(t, app.GuardrailCapabilityReset)
	got := f.stored(t)
	assert.Equal(t, "", got.GuardrailCapability)
	assert.Nil(t, got.GuardrailCapabilityResetBy, "no user is known")
	assert.NotNil(t, got.GuardrailCapabilityResetAt)
}

func TestCapabilityDrift_FullAdminKeeps(t *testing.T) {
	f := newDriftFixture(t, true)
	app, err := f.svc.AddToolToApp(f.app.ID, f.tool2.ID, WithCapabilityActor(f.admin.ID, true))
	require.NoError(t, err)
	assert.False(t, app.GuardrailCapabilityReset)
	assert.Equal(t, "read_only", f.stored(t).GuardrailCapability)
	assert.Empty(t, f.resetNotifications(t))
}

func TestCapabilityDrift_QuietWithoutGuardrails(t *testing.T) {
	f := newDriftFixture(t, false)
	app, err := f.svc.AddToolToApp(f.app.ID, f.tool2.ID, WithCapabilityActor(f.writer.ID, false))
	require.NoError(t, err)
	assert.False(t, app.GuardrailCapabilityReset, "no notice")
	got := f.stored(t)
	assert.Equal(t, "", got.GuardrailCapability, "still cleared")
	assert.Nil(t, got.GuardrailCapabilityResetAt)
	assert.Nil(t, got.GuardrailCapabilityResetBy)
	assert.Empty(t, f.resetNotifications(t), "no notification")
}

func TestCapabilityDrift_EveryResourcePath(t *testing.T) {
	writer := func(f *driftFixture) AppOption { return WithCapabilityActor(f.writer.ID, false) }
	cases := map[string]func(t *testing.T, f *driftFixture) error{
		"RemoveToolFromApp": func(t *testing.T, f *driftFixture) error {
			reset, err := f.svc.RemoveToolFromAppReportingReset(f.app.ID, f.tool.ID, writer(f))
			assert.True(t, reset)
			return err
		},
		"AddDatasourceToApp": func(t *testing.T, f *driftFixture) error {
			return f.svc.AddDatasourceToApp(f.app.ID, f.ds.ID, writer(f))
		},
		"UpdateApp tools": func(t *testing.T, f *driftFixture) error {
			app, err := f.svc.UpdateApp(f.app.ID, "Visor", "", f.writer.ID, nil, []uint{f.llm.ID}, []uint{f.tool.ID, f.tool2.ID}, nil, nil, nil, writer(f))
			if err == nil {
				assert.True(t, app.GuardrailCapabilityReset)
				assert.Equal(t, "", app.GuardrailCapability)
			}
			return err
		},
		"UpdateApp datasources (management gRPC: no actor)": func(t *testing.T, f *driftFixture) error {
			_, err := f.svc.UpdateApp(f.app.ID, "Visor", "", f.writer.ID, []uint{f.ds.ID}, []uint{f.llm.ID}, []uint{f.tool.ID}, nil, nil, nil)
			return err
		},
		"SetAppMCPServers": func(t *testing.T, f *driftFixture) error {
			srv := &models.MCPServer{Name: "Jira", Slug: "jira"}
			require.NoError(t, f.db.Create(srv).Error)
			app, err := f.svc.SetAppMCPServers(f.app.ID, []uint{srv.ID}, writer(f))
			if err == nil {
				assert.True(t, app.GuardrailCapabilityReset)
			}
			return err
		},
		"SetAppPluginResources": func(t *testing.T, f *driftFixture) error {
			prt := &models.PluginResourceType{PluginID: 1, Slug: "kb", Name: "Knowledge base"}
			require.NoError(t, f.db.Create(prt).Error)
			return f.svc.SetAppPluginResources(f.app.ID, prt.ID, []string{"kb-1"}, writer(f))
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newDriftFixture(t, true)
			require.NoError(t, change(t, f))
			got := f.stored(t)
			assert.Equal(t, "", got.GuardrailCapability)
			assert.NotNil(t, got.GuardrailCapabilityResetAt)
		})
	}
}

func TestCapabilityDrift_NoResourceChangeKeeps(t *testing.T) {
	f := newDriftFixture(t, true)
	// Same tools, LLMs and no datasources: only the name changes.
	app, err := f.svc.UpdateApp(f.app.ID, "Visor 2", "new description", f.writer.ID, nil, []uint{f.llm.ID}, []uint{f.tool.ID}, nil, nil, nil, WithCapabilityActor(f.writer.ID, false))
	require.NoError(t, err)
	assert.False(t, app.GuardrailCapabilityReset)
	assert.Equal(t, "read_only", f.stored(t).GuardrailCapability)
}

// .42: a save of the whole App (UpdateApp's) must not write back a
// capability loaded before an administrator changed it.
func TestAppUpdate_DoesNotWriteBackStaleCapability(t *testing.T) {
	f := newDriftFixture(t, false)
	stale := f.stored(t) // loaded at read_only, as UpdateApp loads it
	_, err := f.svc.SetAppGuardrailCapability(f.app.ID, "acting", f.admin.ID)
	require.NoError(t, err)

	stale.Description = "x"
	require.NoError(t, stale.Update(f.db))

	got := f.stored(t)
	assert.Equal(t, "x", got.Description)
	assert.Equal(t, "acting", got.GuardrailCapability)

	// PatchAppMetadata saves the App too.
	_, err = f.svc.PatchAppMetadata(f.app.ID, "k", `"v"`, false)
	require.NoError(t, err)
	assert.Equal(t, "acting", f.stored(t).GuardrailCapability)
}

// Every change of the capability is a pending change, whatever made it, and
// nothing else done to the App is.
func TestGuardrailCapability_PendingChanges(t *testing.T) {
	for _, guarded := range []bool{true, false} { // a visible reset, and a quiet one
		t.Run(fmt.Sprintf("guarded=%v", guarded), func(t *testing.T) {
			f := newDriftFixture(t, guarded)
			listed := func(want bool, msg string, change func() error) {
				t.Helper()
				require.NoError(t, models.MarkNamespacePushed(f.db, "default", time.Now()))
				time.Sleep(5 * time.Millisecond)
				require.NoError(t, change(), msg)
				pending, err := NewSyncStatusService(f.db).GetPendingChanges("default")
				require.NoError(t, err)
				var ids []uint
				for _, c := range pending.Changes {
					if c.Type == "app_guardrails" {
						ids = append(ids, c.ID)
					}
				}
				if want {
					assert.Equal(t, []uint{f.app.ID}, ids, msg)
				} else {
					assert.Empty(t, ids, msg)
				}
			}
			attest := func(value string) func() error {
				return func() error {
					_, err := f.svc.SetAppGuardrailCapability(f.app.ID, value, f.admin.ID)
					return err
				}
			}
			byWriter, byAdmin := WithCapabilityActor(f.writer.ID, false), WithCapabilityActor(f.admin.ID, true)

			listed(false, "an edit that keeps the attestation", func() error {
				_, err := f.svc.UpdateApp(f.app.ID, "Visor 2", "new", f.writer.ID, nil, []uint{f.llm.ID}, []uint{f.tool.ID}, nil, nil, nil, byWriter)
				return err
			})
			listed(false, "a full administrator's grant", func() error {
				_, err := f.svc.AddToolToApp(f.app.ID, f.tool2.ID, byAdmin)
				return err
			})
			listed(false, "the same value", attest("read_only"))
			listed(true, "another value", attest("read_tools"))
			listed(true, "cleared by hand", attest(""))
			listed(true, "attested", attest("read_only"))
			listed(true, "a reset", func() error { return f.svc.RemoveToolFromApp(f.app.ID, f.tool2.ID, byWriter) })
			require.Empty(t, f.stored(t).GuardrailCapability)
			listed(false, "a grant with nothing to reset", func() error {
				_, err := f.svc.AddToolToApp(f.app.ID, f.tool2.ID, byWriter)
				return err
			})
			// It also dismisses the record of a visible reset, which edges do
			// not get.
			listed(false, "cleared again", attest(""))
			assert.Nil(t, f.stored(t).GuardrailCapabilityResetAt)

			// A save of the whole App does not write the time back.
			stale := f.stored(t)
			listed(true, "attested under a stale save", func() error {
				if err := attest("acting")(); err != nil {
					return err
				}
				return stale.Update(f.db)
			})
		})
	}
}

// An App takes its part of the guardrail policy with it when it leaves the
// pushed configuration, and brings it back: that waits for a push, so it is
// listed. An App without any is not.
func TestAppGuardrails_PendingWhenTheAppComesOrGoes(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		give   func(f *driftFixture) error
		listed bool
	}{
		"a capability": {func(f *driftFixture) error { return nil }, true},
		"only an exception": {func(f *driftFixture) error {
			return f.db.Create(&models.GuardrailException{AppID: f.app.ID, FilterID: 1, Channel: "text_user", Action: "log",
				Status: models.GuardrailExceptionApproved, ApprovedAt: &now, Justification: "x", ExpiresAfterDays: 30}).Error
		}, true},
		"only a template": {func(f *driftFixture) error {
			return f.db.Create(&models.AppPromptTemplate{AppID: f.app.ID, Name: "t", Version: 1, PlacementRole: "user", PlacementMessage: "any",
				PlacementAnchor: "start", Status: templates.StatusApproved, ApprovedAt: &now, ExpiresAfterDays: 30}).Error
		}, true},
		"proposals": {func(f *driftFixture) error {
			if err := f.db.Create(&models.AppPromptTemplate{AppID: f.app.ID, Name: "t", Version: 1, PlacementRole: "user", PlacementMessage: "any",
				PlacementAnchor: "start", Status: templates.StatusProposed, ExpiresAfterDays: 30}).Error; err != nil {
				return err
			}
			return f.db.Create(&models.GuardrailException{AppID: f.app.ID, FilterID: 1, Channel: "text_user", Action: "log",
				Status: models.GuardrailExceptionProposed, Justification: "x", ExpiresAfterDays: 30}).Error
		}, false},
		"none": {func(f *driftFixture) error { return nil }, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDriftFixture(t, true)
			if name != "a capability" {
				_, err := f.svc.SetAppGuardrailCapability(f.app.ID, "", f.admin.ID)
				require.NoError(t, err)
			}
			require.NoError(t, c.give(f))
			require.NoError(t, f.db.Model(f.app).UpdateColumn("workspace_id", 2).Error)
			own, other := uint(2), uint(1)
			step := func(what, want string, change func() error) {
				t.Helper()
				require.NoError(t, models.MarkNamespacePushed(f.db, "default", time.Now()))
				time.Sleep(5 * time.Millisecond)
				require.NoError(t, change(), what)
				pending, err := NewSyncStatusService(f.db).GetPendingChangesFor("default", &other)
				require.NoError(t, err)
				if want == "" || !c.listed {
					assert.Empty(t, pending.Changes, what)
					assert.False(t, *pending.Stained, what)
					return
				}
				require.Len(t, pending.Changes, 1, what)
				assert.Equal(t, "app_guardrails", pending.Changes[0].Type, what)
				assert.Equal(t, f.app.ID, pending.Changes[0].ID, what)
				assert.Equal(t, want, pending.Changes[0].Change, what)
				assert.Equal(t, 1, pending.Total, what)
				assert.Equal(t, 1, *pending.OutsideTotal, what)
				assert.True(t, *pending.Stained, what)
				pending, err = NewSyncStatusService(f.db).GetPendingChangesFor("default", &own)
				require.NoError(t, err)
				assert.False(t, *pending.Stained, what)
			}
			active := func(on bool) func() error {
				return func() error { _, err := f.svc.SetAppActive(f.app.ID, on, f.admin.ID); return err }
			}
			step("switched off", PendingChangeUpdated, active(false))
			step("off already", "", active(false))
			step("switched on", PendingChangeUpdated, active(true))
			step("deleted", PendingChangeDeleted, func() error { return f.svc.DeleteApp(f.app.ID) })
			step("nothing since", "", func() error { return nil })
		})
	}
	t.Run("switched off for a portal registration", func(t *testing.T) {
		f := newDriftFixture(t, true)
		require.NoError(t, models.MarkNamespacePushed(f.db, "default", time.Now()))
		time.Sleep(5 * time.Millisecond)
		require.NoError(t, f.svc.bindStandalonePortalAgent(f.app.ID, PortalAgentIdentity{Kind: PortalAgentIdentityKey}, "registered"))
		require.False(t, f.stored(t).IsActive)
		pending, err := NewSyncStatusService(f.db).GetPendingChanges("default")
		require.NoError(t, err)
		require.Len(t, pending.Changes, 1)
		assert.Equal(t, "app_guardrails", pending.Changes[0].Type)
	})
	t.Run("deleted while it was off", func(t *testing.T) {
		f := newDriftFixture(t, true)
		_, err := f.svc.SetAppActive(f.app.ID, false, f.admin.ID)
		require.NoError(t, err)
		require.NoError(t, models.MarkNamespacePushed(f.db, "default", time.Now()))
		time.Sleep(5 * time.Millisecond)
		require.NoError(t, f.svc.DeleteApp(f.app.ID))
		pending, err := NewSyncStatusService(f.db).GetPendingChanges("default")
		require.NoError(t, err)
		assert.Empty(t, pending.Changes, "the edges have none of it")
	})
}

// .44: plugin resources are something Studio cannot classify.
func TestSuggestAppCapability_PluginResourcesAreActing(t *testing.T) {
	f := newDriftFixture(t, false)
	require.NoError(t, f.db.Model(f.app).Association("Tools").Clear())
	prt := &models.PluginResourceType{PluginID: 7, Slug: "kb", Name: "Knowledge base"}
	require.NoError(t, f.db.Create(prt).Error)
	require.NoError(t, f.svc.SetAppPluginResources(f.app.ID, prt.ID, []string{"kb-1"}, WithCapabilityActor(f.admin.ID, true)))

	sug, err := f.svc.SuggestAppCapabilityFor(f.stored(t))
	require.NoError(t, err)
	assert.Equal(t, "acting", string(sug.Suggestion))
	require.Len(t, sug.Reasons, 1)
	assert.Contains(t, sug.Reasons[0], `"Knowledge base" of plugin 7`)
}

// .48: when the reset cannot be written the call fails and the change is not
// saved either: the attestation never stands over changed resources.
func TestCapabilityDrift_ResetFailureFailsClosed(t *testing.T) {
	f := newDriftFixture(t, true)
	bus := eventbridge.NewBus()
	f.svc.SystemEvents = NewSystemEventEmitter(bus, "test")
	var updated atomic.Int32
	bus.Subscribe(TopicAppUpdated, func(eventbridge.Event) { updated.Add(1) })
	require.NoError(t, f.db.Callback().Update().Before("gorm:update").Register("test:fail_capability_reset", func(tx *gorm.DB) {
		if m, ok := tx.Statement.Dest.(map[string]any); ok {
			if v, ok := m["guardrail_capability"]; ok && v == "" {
				tx.AddError(errors.New("injected reset failure"))
			}
		}
	}))
	_, err := f.svc.AddToolToApp(f.app.ID, f.tool2.ID, WithCapabilityActor(f.writer.ID, false))
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrGuardrailCapabilityReset)
	got := f.stored(t)
	assert.Len(t, got.Tools, 1, "the tool was not added")
	assert.Equal(t, "read_only", got.GuardrailCapability)
	assert.Empty(t, f.resetNotifications(t), "nothing was cleared")
	assert.Zero(t, updated.Load(), "nor is an edge told so")

	require.NoError(t, f.db.Callback().Update().Remove("test:fail_capability_reset"))
	reset, err := f.svc.RemoveToolFromAppReportingReset(f.app.ID, f.tool.ID, WithCapabilityActor(f.writer.ID, false))
	require.NoError(t, err)
	assert.True(t, reset)
	assert.Equal(t, "", f.stored(t).GuardrailCapability)
	assert.Positive(t, updated.Load())
}

// midsommar-clean-5xchy: the change and the reset are saved together, so an
// edge that reads the App in between gets neither.
func TestCapabilityDrift_ChangeAndResetAreOneTransaction(t *testing.T) {
	writer := func(f *driftFixture) AppOption { return WithCapabilityActor(f.writer.ID, false) }
	for name, change := range map[string]func(t *testing.T, f *driftFixture) error{
		"AddToolToApp": func(_ *testing.T, f *driftFixture) error {
			_, err := f.svc.AddToolToApp(f.app.ID, f.tool2.ID, writer(f))
			return err
		},
		"RemoveToolFromApp": func(_ *testing.T, f *driftFixture) error {
			return f.svc.RemoveToolFromApp(f.app.ID, f.tool.ID, writer(f))
		},
		"AddDatasourceToApp": func(_ *testing.T, f *driftFixture) error {
			return f.svc.AddDatasourceToApp(f.app.ID, f.ds.ID, writer(f))
		},
		"UpdateApp": func(_ *testing.T, f *driftFixture) error {
			_, err := f.svc.UpdateApp(f.app.ID, "Visor", "", f.writer.ID, nil, []uint{f.llm.ID}, []uint{f.tool.ID, f.tool2.ID}, nil, nil, nil, writer(f))
			return err
		},
		"SetAppMCPServers": func(t *testing.T, f *driftFixture) error {
			srv := &models.MCPServer{Name: "Jira", Slug: "jira"}
			require.NoError(t, f.db.Create(srv).Error)
			_, err := f.svc.SetAppMCPServers(f.app.ID, []uint{srv.ID}, writer(f))
			return err
		},
		"SetAppPluginResources": func(t *testing.T, f *driftFixture) error {
			prt := &models.PluginResourceType{PluginID: 1, Slug: "kb", Name: "Knowledge base"}
			require.NoError(t, f.db.Create(prt).Error)
			return f.svc.SetAppPluginResources(f.app.ID, prt.ID, []string{"kb-1"}, writer(f))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDriftFixture(t, true)
			before, err := appCapabilityResources(f.db, f.app.ID)
			require.NoError(t, err)
			cleared := false
			require.NoError(t, f.db.Callback().Update().Before("gorm:update").Register("test:reset_in_tx", func(tx *gorm.DB) {
				if m, ok := tx.Statement.Dest.(map[string]any); ok && m["guardrail_capability"] == "" {
					cleared = true
					_, inTx := tx.Statement.ConnPool.(gorm.TxCommitter)
					assert.True(t, inTx)
					tx.AddError(errors.New("injected reset failure"))
				}
			}))
			require.ErrorIs(t, change(t, f), ErrGuardrailCapabilityReset)
			assert.True(t, cleared)
			after, err := appCapabilityResources(f.db, f.app.ID)
			require.NoError(t, err)
			assert.Equal(t, before, after, "the change is rolled back with it")
		})
	}
}

// A change that fails half way saves nothing, so nothing is cleared.
func TestCapabilityDrift_FailedChangeKeeps(t *testing.T) {
	f := newDriftFixture(t, true)
	require.NoError(t, f.db.Callback().Create().Before("gorm:create").Register("test:fail_app_tools", func(tx *gorm.DB) {
		if tx.Statement.Table == "app_tools" {
			tx.AddError(errors.New("injected failure"))
		}
	}))
	// The datasources are written before the tools.
	_, err := f.svc.UpdateApp(f.app.ID, "Renamed", "", f.writer.ID, []uint{f.ds.ID}, []uint{f.llm.ID}, []uint{f.tool2.ID}, nil, nil, nil, WithCapabilityActor(f.writer.ID, false))
	require.ErrorContains(t, err, "injected failure")
	got := f.stored(t)
	assert.Empty(t, got.Datasources)
	require.Len(t, got.Tools, 1)
	assert.Equal(t, f.tool.ID, got.Tools[0].ID)
	assert.Equal(t, "read_only", got.GuardrailCapability)
	assert.Empty(t, f.resetNotifications(t))
}
