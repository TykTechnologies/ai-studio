package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Agents registered in the portal without a token client (znqr.275): with a
// SPIFFE ID, or into a project with a generated key.

func spiffeAgent(name, id string, projectID *uint) map[string]interface{} {
	body := map[string]interface{}{"name": name, "identity": map[string]interface{}{"kind": "spiffe", "spiffe_id": id}}
	if projectID != nil {
		body["project_id"] = *projectID
	}
	return body
}

func enterpriseBindings(t *testing.T) {
	t.Helper()
	prev := services.EnterpriseBindingsAvailable
	services.EnterpriseBindingsAvailable = func() bool { return true }
	t.Cleanup(func() { services.EnterpriseBindingsAvailable = prev })
}

// flagged reports whether the App carries the awaiting-approval flag, and
// whether its registration is marked complete.
func (f *myAgentsFixture) flagged(t *testing.T, appID uint) (awaiting, complete bool) {
	t.Helper()
	app, err := f.a.service.GetAppByID(appID)
	require.NoError(t, err)
	flags, _ := app.Metadata[services.AppGovernanceFlagsKey].(map[string]interface{})
	_, awaiting = flags[services.TokenClientPendingApprovalFlag]
	return awaiting, services.IsPortalAgentRegistered(app)
}

// assertFlagged checks that the App is flagged and marked, or neither.
func (f *myAgentsFixture) assertFlagged(t *testing.T, want bool, appID uint) {
	t.Helper()
	awaiting, complete := f.flagged(t, appID)
	assert.Equal(t, [2]bool{want, want}, [2]bool{awaiting, complete}, "awaiting approval, registration complete")
}

// tokenApprovals are the Apps GET /apps?token_approval=pending lists, with
// their awaiting_portal_approval.
func (f *myAgentsFixture) tokenApprovals(t *testing.T) map[string]bool {
	t.Helper()
	var apps []models.App
	db := f.a.service.DB
	require.NoError(t, db.Scopes(models.AppsInTokenApprovals(db)).Find(&apps).Error)
	out := map[string]bool{}
	for i := range apps {
		raw, err := json.Marshal(serializeApp(&apps[i]).Attributes)
		require.NoError(t, err)
		var attrs struct {
			Awaiting bool `json:"awaiting_portal_approval"`
		}
		require.NoError(t, json.Unmarshal(raw, &attrs))
		out[apps[i].Name] = attrs.Awaiting
	}
	return out
}

// bindingStatus is the approval status of the SPIFFE ID's binding, empty
// when no App holds it.
func (f *myAgentsFixture) bindingStatus(t *testing.T, spiffeID string) string {
	t.Helper()
	var bs []models.AppTokenBinding
	require.NoError(t, f.a.service.DB.Where("kind = ? AND client_id = ?", models.AppBindingSPIFFE, spiffeID).Find(&bs).Error)
	if len(bs) == 0 {
		return ""
	}
	require.Len(t, bs, 1)
	return bs[0].ApprovalStatus
}

// failOn fails every update of the table until the returned func runs.
func (f *myAgentsFixture) failOn(t *testing.T, table string, err error) (restore func()) {
	t.Helper()
	db := f.a.service.DB
	name := "test:fail-" + table
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			_ = tx.AddError(err)
		}
	}))
	return func() { require.NoError(t, db.Callback().Update().Remove(name)) }
}

// Of the Apps with a binding or a key that is off, only those an approver
// decides about are in the token approvals.
func TestAppsInTokenApprovals(t *testing.T) {
	f := newMyAgentsFixture(t)
	db := f.a.service.DB
	add := func(name, kind, status, reason string) {
		app, err := f.a.service.CreateApp(name, "", f.alice.ID, nil, nil, nil, nil, nil, nil)
		require.NoError(t, err)
		require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", app.CredentialID).
			Updates(map[string]interface{}{"active": reason == "", "suspended_reason": reason}).Error)
		if kind != "" {
			require.NoError(t, db.Create(&models.AppTokenBinding{AppID: app.ID, Kind: kind, IssuerID: 1, TenantID: "t",
				ClientID: name, ApprovalStatus: status}).Error)
		}
	}
	pending := models.TokenBindingPending
	add("client", models.AppBindingTokenClient, pending, "")
	add("spiffe", models.AppBindingSPIFFE, pending, "")
	add("held key", "", "", models.CredentialSuspendedPendingApproval)
	add("being approved", "", "", models.CredentialSuspendedApproving)

	add("approved", models.AppBindingSPIFFE, models.TokenBindingApproved, "")
	add("rejected", models.AppBindingTokenClient, models.TokenBindingRejected, "")
	add("subject", models.AppBindingTokenSubject, pending, "")
	add("suspended", "", "", models.CredentialSuspendedAgent)

	names := []string{}
	for name := range f.tokenApprovals(t) {
		names = append(names, name)
	}
	assert.ElementsMatch(t, []string{"client", "spiffe", "held key", "being approved"}, names)
}

// administrator adds an administrator and returns its id.
func (f *myAgentsFixture) administrator(t *testing.T) uint {
	t.Helper()
	u := models.NewUser()
	u.Email, u.Name, u.Password, u.EmailVerified, u.IsAdmin = "admin@example.com", "Admin", "hash", true, true
	require.NoError(t, u.Create(f.a.service.DB))
	return u.ID
}

// A standalone agent with a SPIFFE ID is inactive and in the token
// approvals until an approver accepts it, by approving or by activating it;
// rejecting it deletes it and frees the SPIFFE ID.
func TestRegisterMyAgent_SPIFFE(t *testing.T) {
	enterpriseBindings(t)
	f := newMyAgentsFixture(t)
	admin := f.administrator(t)
	const id = "spiffe://example.org/ns/a/sa/bot"

	reg := func(name string) uint {
		code, reg, raw := f.register(t, f.alice, spiffeAgent(name, id, nil))
		require.Equal(t, http.StatusCreated, code, raw)
		assert.Nil(t, reg.Key, "no key is shown for a SPIFFE ID")
		assert.True(t, reg.AwaitingApproval)
		assert.True(t, reg.Data.AwaitingApproval)
		require.Len(t, reg.Data.Bindings, 2)
		assert.Equal(t, models.AppBindingKey, reg.Data.Bindings[0].Kind)
		assert.True(t, reg.Data.Bindings[0].SwitchedOff, "its own key was never switched on")
		assert.Equal(t, models.AppBindingSPIFFE, reg.Data.Bindings[1].Kind)
		app, err := f.a.service.GetAppByID(reg.Data.ID)
		require.NoError(t, err)
		assert.False(t, app.IsActive)
		assert.False(t, app.Credential.Active)
		assert.Equal(t, models.TokenBindingPending, f.bindingStatus(t, id))
		assert.Equal(t, map[string]bool{name: true}, f.tokenApprovals(t))
		return app.ID
	}
	live := func(appID uint) {
		app, err := f.a.service.GetAppByID(appID)
		require.NoError(t, err)
		assert.True(t, app.IsActive)
		assert.True(t, app.Credential.Active)
		f.assertFlagged(t, false, appID)
		assert.Equal(t, models.TokenBindingApproved, f.bindingStatus(t, id))
		assert.Empty(t, f.tokenApprovals(t))
		assert.False(t, services.IsPortalAgentRegistered(app))
	}

	first := reg("First")
	require.NoError(t, f.a.service.RejectTokenBinding(first, 1))
	_, err := f.a.service.GetAppByID(first)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	assert.Empty(t, f.bindingStatus(t, id), "the SPIFFE ID is free again")

	second := reg("Second")
	// A failed approval leaves it awaiting approval.
	restore := f.failOn(t, "credentials", errors.New("refused"))
	_, err = f.a.service.ApproveTokenBinding(second, admin)
	assert.ErrorContains(t, err, "refused")
	restore()
	f.assertFlagged(t, true, second)
	assert.Equal(t, models.TokenBindingPending, f.bindingStatus(t, id))
	app, err := f.a.service.GetAppByID(second)
	require.NoError(t, err)
	assert.False(t, app.IsActive)

	_, err = f.a.service.ApproveTokenBinding(second, admin)
	require.NoError(t, err)
	live(second)
	_, err = f.a.service.ApproveTokenBinding(second, admin)
	assert.ErrorIs(t, err, services.ErrTokenBindingNotPending)
	assert.ErrorIs(t, f.a.service.RejectTokenBinding(second, 1), services.ErrTokenBindingNotPending)

	// Taken now, whoever asks, without naming the App.
	before := f.appCount(t)
	for _, u := range []*models.User{f.alice, f.bob} {
		code, _, raw := f.register(t, u, spiffeAgent("Claim", id, nil))
		assert.Equal(t, http.StatusConflict, code, raw)
		assert.NotContains(t, raw, "Second")
	}
	assert.Equal(t, before, f.appCount(t), "no App is left behind")

	require.NoError(t, f.a.service.DeleteApp(second))

	// Activated after an administrator deleted its pending SPIFFE ID: it
	// awaits nothing.
	bare := reg("Bare")
	require.NoError(t, models.DeleteAppBindings(f.a.service.DB, bare))
	_, err = f.a.service.SetAppActive(bare, true, admin)
	require.NoError(t, err)
	f.assertFlagged(t, false, bare)

	// Given a token client while its SPIFFE ID waits: approving decides
	// about the SPIFFE ID too.
	both := reg("Both")
	require.NoError(t, models.CreateAppBinding(f.a.service.DB, &models.AppTokenBinding{AppID: both, Kind: models.AppBindingTokenClient,
		IssuerID: 1, TenantID: "t", ClientID: "c", ApprovalStatus: models.TokenBindingApproved}))
	_, err = f.a.service.ApproveTokenBinding(both, admin)
	require.NoError(t, err)
	live(both)
	require.NoError(t, f.a.service.DeleteApp(both))

	// Only an administrator approves a SPIFFE ID, whichever way.
	third := reg("Third")
	_, err = f.a.service.ApproveTokenBinding(third, f.alice.ID)
	assert.ErrorIs(t, err, services.ErrSPIFFEApprovalNeedsAdmin)
	_, err = f.a.service.SetAppActive(third, true, f.alice.ID)
	assert.ErrorIs(t, err, services.ErrSPIFFEApprovalNeedsAdmin)
	f.assertFlagged(t, true, third)
	assert.Equal(t, models.TokenBindingPending, f.bindingStatus(t, id))
	app, err = f.a.service.GetAppByID(third)
	require.NoError(t, err)
	assert.False(t, app.IsActive)
	_, err = f.a.service.SetAppActive(third, true, admin)
	require.NoError(t, err)
	live(third)
}

// Activated by an approver while it is being registered, before its SPIFFE ID
// is stored, an agent still awaits an administrator for the SPIFFE ID.
func TestRegisterMyAgent_SPIFFEActivatedMeanwhile(t *testing.T) {
	enterpriseBindings(t)
	f := newMyAgentsFixture(t)
	admin := f.administrator(t)
	const id = "spiffe://example.org/early"
	// The registration tells the edges that the App is off just before it
	// stores the binding.
	bus := eventbridge.NewBus()
	f.a.service.SystemEvents = services.NewSystemEventEmitter(bus, "test")
	var activated uint
	bus.Subscribe(services.TopicAppUpdated, func(ev eventbridge.Event) {
		if activated != 0 {
			return
		}
		var app models.App
		require.NoError(t, f.a.service.DB.Last(&app).Error)
		require.False(t, app.IsActive)
		require.Empty(t, f.bindingStatus(t, id), "not stored yet")
		activated = app.ID
		_, err := f.a.service.SetAppActive(app.ID, true, f.alice.ID)
		require.NoError(t, err)
	})
	code, reg, raw := f.register(t, f.alice, spiffeAgent("Early", id, nil))
	require.Equal(t, http.StatusCreated, code, raw)
	require.Equal(t, reg.Data.ID, activated)
	f.assertFlagged(t, true, activated)
	app, err := f.a.service.GetAppByID(activated)
	require.NoError(t, err)
	assert.False(t, app.IsActive, "off again: its SPIFFE ID is pending")
	assert.Equal(t, models.TokenBindingPending, f.bindingStatus(t, id))
	assert.Equal(t, map[string]bool{"Early": true}, f.tokenApprovals(t))

	_, err = f.a.service.ApproveTokenBinding(activated, f.alice.ID)
	assert.ErrorIs(t, err, services.ErrSPIFFEApprovalNeedsAdmin)
	_, err = f.a.service.ApproveTokenBinding(activated, admin)
	require.NoError(t, err)
	f.assertFlagged(t, false, activated)
	assert.Equal(t, models.TokenBindingApproved, f.bindingStatus(t, id))
	assert.Empty(t, f.tokenApprovals(t))
}

// Somebody who is no administrator may finish an approval an administrator
// began, but not approve another SPIFFE ID added since.
func TestApproveAgent_SecondSPIFFENeedsAnAdministrator(t *testing.T) {
	enterpriseBindings(t)
	const first, second = "spiffe://example.org/first", "spiffe://example.org/second"
	setup := func(t *testing.T, member bool) (*myAgentsFixture, uint) {
		f := newMyAgentsFixture(t)
		body := spiffeAgent("Agent", first, nil)
		if member {
			f.withPendingAgents()
			f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})
			body = spiffeAgent("Agent", first, &f.apollo.ID)
		}
		code, reg, raw := f.register(t, f.alice, body)
		require.Equal(t, http.StatusCreated, code, raw)
		// The administrator's approval stopped after it approved the first.
		db, id := f.a.service.DB, reg.Data.ID
		require.NoError(t, db.Model(&models.AppTokenBinding{}).Where("app_id = ?", id).Update("approval_status", models.TokenBindingApproved).Error)
		if member {
			app, err := f.a.service.GetAppByID(id)
			require.NoError(t, err)
			require.NoError(t, db.Model(&models.ProjectMember{}).Where("app_id = ?", id).Update("status", models.ProjectMemberActive).Error)
			require.NoError(t, db.Model(&models.App{}).Where("id = ?", id).UpdateColumn("agent_status", models.AgentStatusActive).Error)
			require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", app.CredentialID).
				Updates(map[string]interface{}{"active": true, "suspended_reason": ""}).Error)
		}
		require.NoError(t, models.CreateAppBinding(db, &models.AppTokenBinding{AppID: id, Kind: models.AppBindingSPIFFE,
			ClientID: second, ApprovalStatus: models.TokenBindingPending}))
		return f, id
	}
	t.Run("standalone", func(t *testing.T) {
		f, id := setup(t, false)
		_, err := f.a.service.ApproveTokenBinding(id, f.alice.ID)
		assert.ErrorIs(t, err, services.ErrSPIFFEApprovalNeedsAdmin)
		_, err = f.a.service.SetAppActive(id, true, f.alice.ID)
		assert.ErrorIs(t, err, services.ErrSPIFFEApprovalNeedsAdmin)
		assert.Equal(t, models.TokenBindingPending, f.bindingStatus(t, second))
		f.assertFlagged(t, true, id)
	})
	t.Run("member", func(t *testing.T) {
		f, id := setup(t, true)
		_, err := f.a.service.ApproveTokenBinding(id, f.alice.ID)
		assert.Error(t, err)
		assert.Equal(t, models.TokenBindingPending, f.bindingStatus(t, second))
		f.assertFlagged(t, true, id)
	})
}

// A project's agent with a generated key or a SPIFFE ID: a pending agent
// member, marked complete when everything else is stored, and approved or
// rejected through the project. The key is returned once.
func TestRegisterMyAgent_MemberWithoutTokenClient(t *testing.T) {
	enterpriseBindings(t)
	const id = "spiffe://example.org/member"
	keyMember := func(f *myAgentsFixture) map[string]interface{} {
		body := keyAgent("Member")
		body["project_id"] = f.apollo.ID
		return body
	}
	spiffeMember := func(f *myAgentsFixture) map[string]interface{} { return spiffeAgent("Member", id, &f.apollo.ID) }

	for name, tc := range map[string]struct {
		body   func(*myAgentsFixture) map[string]interface{}
		key    bool
		status [3]string // of the SPIFFE ID: registered, approved, rejected
	}{
		"key":    {body: keyMember, key: true},
		"spiffe": {body: spiffeMember, status: [3]string{models.TokenBindingPending, models.TokenBindingApproved, models.TokenBindingRejected}},
	} {
		setup := func(t *testing.T) (*myAgentsFixture, *pendingAgentsSpy, uint) {
			f := newMyAgentsFixture(t)
			spy := f.withPendingAgents()
			f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})
			code, reg, raw := f.register(t, f.alice, tc.body(f))
			require.Equal(t, http.StatusCreated, code, raw)
			assert.True(t, reg.AwaitingApproval)
			assert.True(t, reg.Data.AwaitingApproval)
			app, err := f.a.service.GetAppByID(reg.Data.ID)
			require.NoError(t, err)
			assert.False(t, app.Credential.Active)
			if tc.key {
				require.NotNil(t, reg.Key)
				assert.NotEmpty(t, reg.Key.Secret)
				assert.Equal(t, app.Credential.Secret, reg.Key.Secret)
			} else {
				assert.Nil(t, reg.Key)
			}
			f.assertFlagged(t, true, app.ID)
			assert.Equal(t, tc.status[0], f.bindingStatus(t, id))
			assert.Equal(t, map[string]bool{"Member": true}, f.tokenApprovals(t))
			return f, spy, app.ID
		}
		settled := func(t *testing.T, f *myAgentsFixture, appID uint) {
			f.assertFlagged(t, false, appID)
			app, err := f.a.service.GetAppByID(appID)
			require.NoError(t, err)
			assert.False(t, services.IsPortalAgentRegistered(app))
			_, err = f.a.service.ApproveTokenBinding(appID, 1)
			assert.ErrorIs(t, err, services.ErrTokenBindingNotPending)
			assert.ErrorIs(t, f.a.service.RejectTokenBinding(appID, 1), services.ErrTokenBindingNotPending)
			_, err = f.a.service.GetAppByID(appID)
			assert.NoError(t, err, "a project's agent is never deleted")
		}

		t.Run(name+": approve", func(t *testing.T) {
			f, spy, appID := setup(t)
			admin := f.administrator(t)
			_, err := f.a.service.ApproveTokenBinding(appID, admin)
			require.NoError(t, err)
			assert.Equal(t, []uint{appID}, spy.approved)
			assert.Equal(t, []uint{admin}, spy.approvedFor, "the audit names who approved")
			assert.Equal(t, tc.status[1], f.bindingStatus(t, id))
			assert.Empty(t, f.tokenApprovals(t))
			settled(t, f, appID)
		})
		t.Run(name+": reject", func(t *testing.T) {
			f, spy, appID := setup(t)
			require.NoError(t, f.a.service.RejectTokenBinding(appID, 1))
			assert.Equal(t, []uint{appID}, spy.rejected)
			assert.Equal(t, []uint{1}, spy.rejectedFor, "the audit names who rejected")
			assert.Equal(t, tc.status[2], f.bindingStatus(t, id), "the SPIFFE ID stays reserved")
			settled(t, f, appID)
		})
		// A decision that stopped before its flag was cleared: the same
		// decision finishes it, by anyone who may approve (the SPIFFE ID is
		// approved already); the other one is refused.
		t.Run(name+": approved, flag left", func(t *testing.T) {
			f, spy, appID := setup(t)
			require.NoError(t, spy.ApprovePendingAgentMember(projects.WithApprover(t.Context(), f.administrator(t)), appID))
			assert.ErrorIs(t, f.a.service.RejectTokenBinding(appID, 1), services.ErrTokenBindingNotPending)
			f.assertFlagged(t, true, appID)
			_, err := f.a.service.ApproveTokenBinding(appID, 1)
			require.NoError(t, err)
			settled(t, f, appID)
		})
		t.Run(name+": rejected, flag left", func(t *testing.T) {
			f, spy, appID := setup(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			require.NoError(t, spy.RejectPendingAgentMember(ctx, appID))
			_, err := f.a.service.ApproveTokenBinding(appID, 1)
			assert.ErrorIs(t, err, services.ErrTokenBindingNotPending)
			f.assertFlagged(t, true, appID)
			require.NoError(t, f.a.service.RejectTokenBinding(appID, 1))
			settled(t, f, appID)
		})
		t.Run(name+": cannot be marked complete", func(t *testing.T) {
			f := newMyAgentsFixture(t)
			spy := f.withPendingAgents()
			f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})
			db, failed := f.a.service.DB, 0
			const cb = "test:fail-marker"
			require.NoError(t, db.Callback().Update().Before("gorm:update").Register(cb, func(tx *gorm.DB) {
				if app, ok := tx.Statement.Dest.(*models.App); ok && services.IsPortalAgentRegistered(app) {
					failed++
					_ = tx.AddError(errors.New("disk full"))
				}
			}))
			code, _, raw := f.register(t, f.alice, tc.body(f))
			require.NoError(t, db.Callback().Update().Remove(cb))
			assert.Equal(t, http.StatusInternalServerError, code, raw)
			assert.Equal(t, 1, failed, "the write that marks it complete")
			require.Len(t, spy.rejected, 1, "the member is withdrawn")
			f.assertFlagged(t, false, spy.rejected[0])
			assert.Empty(t, f.bindingStatus(t, id), "the SPIFFE ID is free again")
			assert.Empty(t, spy.badContexts)
		})
	}
}
