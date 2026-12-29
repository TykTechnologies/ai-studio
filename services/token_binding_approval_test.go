package services

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pendingTokenClientApp is an App as auto-provisioning leaves it when
// approval is required (TAS-51): inactive, flagged, its key inactive, its
// binding pending.
func pendingTokenClientApp(t *testing.T, svc *Service) *models.App {
	t.Helper()
	owner := createTestAppUser(t, svc, "system@test.com", "System")
	app, err := svc.CreateApp("Auto: Support [client-1]", "", owner.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	inactive := false
	_, _, err = svc.SetAppGovernanceState(app.ID, &inactive, map[string]string{TokenClientPendingApprovalFlag: TokenClientPendingApprovalValue}, "pending", tokenClientFlagSetter)
	require.NoError(t, err)
	require.NoError(t, svc.DB.Create(&models.TokenIssuer{ID: 1, Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.com", Enabled: true}).Error)
	require.NoError(t, svc.DB.Create(&models.AppTokenBinding{AppID: app.ID, IssuerID: 1, TenantID: "t", ClientID: "client-1",
		ApprovalStatus: models.TokenBindingPending, AutoProvisioned: true}).Error)
	return app
}

func tokenBindingStatus(t *testing.T, db *gorm.DB, appID uint) string {
	t.Helper()
	b, err := models.GetAppTokenBinding(db, appID)
	require.NoError(t, err)
	return b.ApprovalStatus
}

// assertApproved: the App is active, unflagged, its key active and its
// binding approved.
func assertApproved(t *testing.T, svc *Service, appID uint) {
	t.Helper()
	app, err := svc.GetAppByID(appID)
	require.NoError(t, err)
	assert.True(t, app.IsActive, "the App is active")
	assert.True(t, app.Credential.Active, "its key is active")
	flags, _ := app.Metadata[AppGovernanceFlagsKey].(map[string]interface{})
	assert.NotContains(t, flags, TokenClientPendingApprovalFlag, "the pending flag is cleared")
	assert.Equal(t, models.TokenBindingApproved, tokenBindingStatus(t, svc.DB, appID))
}

// Approving activates the App and its key and approves the binding; it
// applies only to an App awaiting approval.
func TestApproveTokenBinding(t *testing.T) {
	svc, _ := setupAppTest(t)
	app := pendingTokenClientApp(t, svc)

	_, err := svc.ApproveTokenBinding(app.ID, 0)
	require.NoError(t, err)
	assertApproved(t, svc, app.ID)

	_, err = svc.ApproveTokenBinding(app.ID, 0)
	assert.ErrorIs(t, err, ErrTokenBindingNotPending)
	assert.ErrorIs(t, svc.RejectTokenBinding(app.ID, 0), ErrTokenBindingNotPending, "an approved App is not rejected")
	_, err = svc.GetAppByID(app.ID)
	assert.NoError(t, err)

	_, err = svc.ApproveTokenBinding(app.ID+100, 0)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

// Rejecting deletes the App and its binding.
func TestRejectTokenBinding(t *testing.T) {
	svc, db := setupAppTest(t)
	app := pendingTokenClientApp(t, svc)

	require.NoError(t, svc.RejectTokenBinding(app.ID, 0))
	_, err := svc.GetAppByID(app.ID)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	_, err = models.GetAppTokenBinding(db, app.ID)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

// Approve and reject act on the App's token client only: a pending binding
// of another kind is neither approved nor a reason to reject the App
// (znqr.68, from the .90 review).
func TestTokenBindingApproval_TokenClientOnly(t *testing.T) {
	svc, db := setupAppTest(t)
	owner := createTestAppUser(t, svc, "agents@test.com", "Agents")
	app, err := svc.CreateApp("agent", "", owner.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	other := &models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingSPIFFE, ClientID: "spiffe://example.org/agent",
		ApprovalStatus: models.TokenBindingPending}
	require.NoError(t, db.Create(other).Error)

	_, err = svc.ApproveTokenBinding(app.ID, 0)
	assert.ErrorIs(t, err, ErrTokenBindingNotPending)
	assert.ErrorIs(t, svc.RejectTokenBinding(app.ID, 0), ErrTokenBindingNotPending)
	require.NoError(t, db.First(other, other.ID).Error)
	assert.Equal(t, models.TokenBindingPending, other.ApprovalStatus, "not approved by the token client's approval")
	_, err = svc.GetAppByID(app.ID)
	assert.NoError(t, err, "not deleted")

	// With a pending token client too, approval moves only that one.
	pending := pendingTokenClientApp(t, svc)
	spiffe := &models.AppTokenBinding{AppID: pending.ID, Kind: models.AppBindingSPIFFE, ClientID: "spiffe://example.org/pending",
		ApprovalStatus: models.TokenBindingPending}
	require.NoError(t, db.Create(spiffe).Error)
	_, err = svc.ApproveTokenBinding(pending.ID, 0)
	require.NoError(t, err)
	assertApproved(t, svc, pending.ID)
	require.NoError(t, db.First(spiffe, spiffe.ID).Error)
	assert.Equal(t, models.TokenBindingPending, spiffe.ApprovalStatus)
}

// Activating an App awaiting approval (the Apps UI) approves it.
func TestSetAppActiveApprovesAPendingTokenClient(t *testing.T) {
	svc, _ := setupAppTest(t)
	app := pendingTokenClientApp(t, svc)

	_, err := svc.SetAppActive(app.ID, true, 0)
	require.NoError(t, err)
	assertApproved(t, svc, app.ID)
}

// An approval that cannot activate the App leaves it pending, so it stays
// in the approvals list, never approved but inactive.
func TestApproveTokenBinding_FailedActivationStaysPending(t *testing.T) {
	svc, db := setupAppTest(t)
	app := pendingTokenClientApp(t, svc)
	boom := errors.New("refused")
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:refuse_app_updates", func(tx *gorm.DB) {
		if tx.Statement.Table == "apps" {
			_ = tx.AddError(boom)
		}
	}))

	_, err := svc.ApproveTokenBinding(app.ID, 0)
	require.ErrorIs(t, err, boom)
	require.NoError(t, db.Callback().Update().Remove("test:refuse_app_updates"))

	assertStillPending(t, svc, app.ID)
}

// assertStillPending: the App is inactive, flagged, its key inactive and its
// binding pending.
func assertStillPending(t *testing.T, svc *Service, appID uint) {
	t.Helper()
	assert.Equal(t, models.TokenBindingPending, tokenBindingStatus(t, svc.DB, appID))
	app, err := svc.GetAppByID(appID)
	require.NoError(t, err)
	assert.False(t, app.IsActive, "the App is inactive")
	assert.False(t, app.Credential.Active, "its key is inactive")
	flags, _ := app.Metadata[AppGovernanceFlagsKey].(map[string]interface{})
	assert.Contains(t, flags, TokenClientPendingApprovalFlag, "the pending flag is kept")
}

// An approval that fails at the last step, the key, after the App was
// activated and its flag cleared, undoes those: the App is inactive and
// flagged again, its binding pending.
func TestApproveTokenBinding_FailedKeyActivationStaysPending(t *testing.T) {
	svc, db := setupAppTest(t)
	app := pendingTokenClientApp(t, svc)
	require.False(t, app.Credential.Active, "the provisioned key starts inactive")
	boom := errors.New("refused")
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:refuse_credential_updates", func(tx *gorm.DB) {
		if tx.Statement.Table == "credentials" {
			_ = tx.AddError(boom)
		}
	}))

	_, err := svc.ApproveTokenBinding(app.ID, 0)
	require.ErrorIs(t, err, boom)
	require.NoError(t, db.Callback().Update().Remove("test:refuse_credential_updates"))

	assertStillPending(t, svc, app.ID)
	_, err = svc.ApproveTokenBinding(app.ID, 0)
	require.NoError(t, err, "it can be approved once the failure is gone")
	assertApproved(t, svc, app.ID)
}

// ceProjects is a projects service without pending agent members, as in
// Community Edition.
type ceProjects struct{ projects.Service }

// A project's agent App whose projects service cannot say whether it
// awaits approval is refused, not approved or deleted as a plain App
// (znqr.15 review n2: fail closed).
func TestTokenBindingApproval_ProjectAgentWithoutProjectsFailsClosed(t *testing.T) {
	svc, _ := setupAppTest(t)
	app := pendingTokenClientApp(t, svc)
	require.NoError(t, svc.DB.Model(&models.App{}).Where("id = ?", app.ID).
		UpdateColumns(map[string]interface{}{"managed_by_project": true, "kind": models.AppKindAgent}).Error)
	svc.Projects = ceProjects{}

	_, err := svc.ApproveTokenBinding(app.ID, 0)
	assert.ErrorIs(t, err, projects.ErrEnterpriseFeature)
	assert.ErrorIs(t, svc.RejectTokenBinding(app.ID, 0), projects.ErrEnterpriseFeature)

	b, err := models.GetAppTokenBinding(svc.DB, app.ID)
	require.NoError(t, err)
	assert.Equal(t, models.TokenBindingPending, b.ApprovalStatus, "not approved")
	got, err := svc.GetAppByID(app.ID)
	require.NoError(t, err, "not deleted")
	assert.False(t, got.IsActive)
	assert.False(t, got.Credential.Active)
}

// pendingWAGAgent is an agent as provisioning leaves it for a new client that
// presented a Workload Authorization Grant (TAS-154).
func pendingWAGAgent(t *testing.T, svc *Service, client string) *models.App {
	t.Helper()
	owner := createTestAppUser(t, svc, client+"@test.com", "System")
	app, err := svc.CreateApp("Auto: "+client, "", owner.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{}))
	require.NoError(t, err)
	inactive := false
	_, _, err = svc.SetAppGovernanceState(app.ID, &inactive, map[string]string{TokenClientPendingApprovalFlag: TokenClientPendingApprovalValue}, "pending", tokenClientFlagSetter)
	require.NoError(t, err)
	require.NoError(t, svc.DB.Create(&models.AppTokenBinding{AppID: app.ID, IssuerID: 1, TenantID: "t", ClientID: client,
		ApprovalStatus: models.TokenBindingPending, AutoProvisioned: true, Origin: models.TokenBindingOriginWAG}).Error)
	return app
}

// pendingAgentOf is an agent that awaits approval of a client of the issuer,
// bound in another way than by a grant (the portal, say).
func pendingAgentOf(t *testing.T, svc *Service, client string, issuerID uint) *models.App {
	t.Helper()
	app := pendingWAGAgent(t, svc, client)
	require.NoError(t, svc.DB.Model(&models.AppTokenBinding{}).Where("app_id = ?", app.ID).
		Updates(map[string]interface{}{"origin": "", "issuer_id": issuerID}).Error)
	return app
}

func wagIssuer(t *testing.T, db *gorm.DB, accept bool) uint {
	t.Helper()
	slug := fmt.Sprintf("idp-%t", accept)
	iss := &models.TokenIssuer{Name: slug, Slug: slug, IssuerURL: "https://" + slug + ".example.com", Enabled: true, AcceptWAG: accept}
	require.NoError(t, db.Create(iss).Error)
	return iss.ID
}

// wagApprovers are an administrator and those who may not approve a WAG's
// agent.
func wagApprovers(t *testing.T, db *gorm.DB) (admin uint, others map[string]uint) {
	t.Helper()
	add := func(email string, isAdmin, disabled bool) uint {
		u := &models.User{Email: email, Name: email, IsAdmin: isAdmin, Disabled: disabled}
		require.NoError(t, db.Create(u).Error)
		return u.ID
	}
	return add("admin@test.com", true, false), map[string]uint{
		"nobody": 0, "a user": add("user@test.com", false, false), "a disabled administrator": add("gone@test.com", true, true),
	}
}

// Whichever route activates an agent that registered with a WAG, only an
// administrator approves it (S7); a refusal changes nothing.
func TestWAGApproval_NeedsAdmin_SQLite_Postgres(t *testing.T) {
	forEachWAGEngine(t, testWAGApprovalNeedsAdmin)
}

// forEachWAGEngine runs body on SQLite and Postgres (the _Postgres in a test's
// name has CI run it on Postgres).
func forEachWAGEngine(t *testing.T, body func(t *testing.T, open func(t *testing.T) (*Service, *gorm.DB))) {
	t.Run("sqlite", func(t *testing.T) {
		body(t, func(t *testing.T) (*Service, *gorm.DB) { db := pgtest.OpenSQLite(t); return NewService(db), db })
	})
	t.Run("postgres", func(t *testing.T) {
		body(t, func(t *testing.T) (*Service, *gorm.DB) { db := pgtest.OpenPostgres(t, 6); return NewService(db), db })
	})
}

func testWAGApprovalNeedsAdmin(t *testing.T, open func(t *testing.T) (*Service, *gorm.DB)) {
	active := true
	routes := map[string]func(svc *Service, appID, by uint) error{
		"approve":  func(svc *Service, appID, by uint) error { _, err := svc.ApproveTokenBinding(appID, by); return err },
		"activate": func(svc *Service, appID, by uint) error { _, err := svc.SetAppActive(appID, true, by); return err },
	}
	// However the binding was made, the issuer's grants would be accepted for
	// the agent once it is approved (S8).
	agents := map[string]func(t *testing.T, svc *Service) *models.App{
		"registered with a grant": func(t *testing.T, svc *Service) *models.App { return pendingWAGAgent(t, svc, "wag-agent") },
		"another origin, an issuer that accepts WAGs": func(t *testing.T, svc *Service) *models.App {
			return pendingAgentOf(t, svc, "agent", wagIssuer(t, svc.DB, true))
		},
	}
	for name, route := range routes {
		for made, agent := range agents {
			t.Run(name+", "+made, func(t *testing.T) {
				svc, db := open(t)
				app := agent(t, svc)
				admin, others := wagApprovers(t, db)
				for who, by := range others {
					assert.ErrorIs(t, route(svc, app.ID, by), ErrWAGApprovalNeedsAdmin, who)
					assertStillPending(t, svc, app.ID)
					assert.ErrorIs(t, svc.CheckAppActivation(storedApp(t, svc, app.ID), by), ErrWAGApprovalNeedsAdmin, who)
				}
				assert.NoError(t, svc.CheckAppActivation(storedApp(t, svc, app.ID), admin))
				require.NoError(t, route(svc, app.ID, admin))
				assertApproved(t, svc, app.ID)
			})
		}
	}

	t.Run("a plugin", func(t *testing.T) {
		svc, _ := open(t)
		app := pendingWAGAgent(t, svc, "wag-agent")
		_, _, err := svc.SetAppGovernanceState(app.ID, &active, map[string]string{"review": "done"}, "", "plugin:1")
		assert.ErrorIs(t, err, ErrWAGApprovalNeedsAdmin)
		assertStillPending(t, svc, app.ID)
		flags, _ := storedApp(t, svc, app.ID).Metadata[AppGovernanceFlagsKey].(map[string]interface{})
		assert.NotContains(t, flags, "review", "a refused activation writes no flag")
	})
}

// interruptedApproval leaves app as an approval that stopped (a crash) after
// its binding was approved and before the App was activated does.
func interruptedApproval(t *testing.T, svc *Service, app *models.App) {
	t.Helper()
	require.NoError(t, svc.DB.Model(&models.AppTokenBinding{}).Where("app_id = ?", app.ID).
		Update("approval_status", models.TokenBindingApproved).Error)
}

// Finishing an approval that stopped halfway takes an administrator as well,
// also when the issuer has accepted WAGs only since; a refusal changes nothing.
func TestWAGApproval_FinishingNeedsAdmin_SQLite_Postgres(t *testing.T) {
	forEachWAGEngine(t, func(t *testing.T, open func(t *testing.T) (*Service, *gorm.DB)) {
		active := true
		for route, activate := range map[string]func(svc *Service, appID, by uint) error{
			"approve":  func(svc *Service, appID, by uint) error { _, err := svc.ApproveTokenBinding(appID, by); return err },
			"activate": func(svc *Service, appID, by uint) error { _, err := svc.SetAppActive(appID, true, by); return err },
		} {
			for made, origin := range map[string]string{"registered with a grant": models.TokenBindingOriginWAG, "the issuer accepts WAGs since": ""} {
				t.Run(route+", "+made, func(t *testing.T) {
					svc, db := open(t)
					issuer := wagIssuer(t, db, false)
					app := pendingAgentOf(t, svc, "agent", issuer)
					require.NoError(t, db.Model(&models.AppTokenBinding{}).Where("app_id = ?", app.ID).Update("origin", origin).Error)
					interruptedApproval(t, svc, app)
					if origin == "" {
						require.NoError(t, svc.CheckAppActivation(storedApp(t, svc, app.ID), 0), "not before it accepts them")
						require.NoError(t, db.Model(&models.TokenIssuer{}).Where("id = ?", issuer).Update("accept_wag", true).Error)
					}
					unchanged := func(who string) {
						got := storedApp(t, svc, app.ID)
						assert.False(t, got.IsActive, who)
						assert.False(t, got.Credential.Active, who)
						assert.True(t, tokenClientFlagged(got), who)
						assert.Equal(t, models.TokenBindingApproved, tokenBindingStatus(t, db, app.ID), who)
					}
					admin, others := wagApprovers(t, db)
					for who, by := range others {
						assert.ErrorIs(t, activate(svc, app.ID, by), ErrWAGApprovalNeedsAdmin, who)
						assert.ErrorIs(t, svc.CheckAppActivation(storedApp(t, svc, app.ID), by), ErrWAGApprovalNeedsAdmin, who)
						unchanged(who)
					}
					_, _, err := svc.SetAppGovernanceState(app.ID, &active, nil, "", "plugin:1")
					assert.ErrorIs(t, err, ErrWAGApprovalNeedsAdmin)
					unchanged("a plugin")

					require.NoError(t, svc.CheckAppActivation(storedApp(t, svc, app.ID), admin))
					require.NoError(t, activate(svc, app.ID, admin))
					got := storedApp(t, svc, app.ID)
					assert.True(t, got.IsActive)
					assert.False(t, tokenClientFlagged(got))
				})
			}
		}
	})
}

// betweenApprovalSteps runs write once, after ApproveTokenBinding's first
// transaction read the App's bindings and committed, and before its second one.
func betweenApprovalSteps(t *testing.T, db *gorm.DB, write func() error) (ran *bool) {
	t.Helper()
	decided := false
	ran = new(bool)
	inTx := func(tx *gorm.DB) bool { _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); return ok }
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:between_steps", func(tx *gorm.DB) {
		switch table := tx.Statement.Table; {
		case *ran:
		case inTx(tx) && table == "app_token_bindings":
			decided = true
		case !inTx(tx) && table == "apps" && decided:
			*ran = true
			assert.NoError(t, write())
		}
	}))
	return ran
}

// An identity written while an administrator approves the App is not approved
// with it, as they have not seen it: the App keeps waiting. Approving it again
// accepts the identity.
func TestApproveTokenBinding_IdentityAddedMeanwhile_SQLite_Postgres(t *testing.T) {
	forEachWAGEngine(t, func(t *testing.T, open func(t *testing.T) (*Service, *gorm.DB)) {
		portal := func(id PortalAgentIdentity) func(svc *Service, app *models.App) error {
			return func(svc *Service, app *models.App) error {
				return svc.bindStandalonePortalAgent(app.ID, id, "registered")
			}
		}
		for name, tc := range map[string]struct {
			kind string
			bind func(svc *Service, app *models.App) error
		}{
			"a WAG's client": {models.AppBindingTokenClient, func(svc *Service, app *models.App) error {
				return models.CreateAppBinding(svc.DB, &models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingTokenClient, IssuerID: 1, TenantID: "t", ClientID: "agent",
					ApprovalStatus: models.TokenBindingPending, AutoProvisioned: true, Origin: models.TokenBindingOriginWAG})
			}},
			"an IdP client from the portal": {models.AppBindingTokenClient, portal(PortalAgentIdentity{Kind: PortalAgentIdentityIdP, IssuerID: 1, TenantID: "t", ClientID: "agent"})},
			"a SPIFFE ID from the portal":   {models.AppBindingSPIFFE, portal(PortalAgentIdentity{Kind: PortalAgentIdentitySPIFFE, SPIFFEID: "spiffe://example.org/agent"})},
		} {
			t.Run(name, func(t *testing.T) {
				svc, db := open(t)
				app := pendingWAGAgent(t, svc, "agent")
				require.NoError(t, db.Where("app_id = ?", app.ID).Delete(&models.AppTokenBinding{}).Error)
				admin, _ := wagApprovers(t, db)
				status := func() string {
					var b models.AppTokenBinding
					require.NoError(t, db.Where("app_id = ? AND kind = ?", app.ID, tc.kind).First(&b).Error)
					return b.ApprovalStatus
				}

				ran := betweenApprovalSteps(t, db, func() error { return tc.bind(svc, app) })
				_, err := svc.ApproveTokenBinding(app.ID, admin)
				require.True(t, *ran, "the identity was written between the two steps")
				assert.ErrorIs(t, err, ErrIdentityAddedMeanwhile)
				got := storedApp(t, svc, app.ID)
				assert.False(t, got.IsActive)
				assert.False(t, got.Credential.Active)
				assert.True(t, tokenClientFlagged(got))
				assert.Equal(t, models.TokenBindingPending, status())

				_, err = svc.ApproveTokenBinding(app.ID, admin)
				require.NoError(t, err)
				got = storedApp(t, svc, app.ID)
				assert.True(t, got.IsActive)
				assert.True(t, got.Credential.Active)
				assert.False(t, tokenClientFlagged(got))
				assert.Equal(t, models.TokenBindingApproved, status())
			})
		}
	})
}

// The approver is checked in both transactions: an issuer that starts
// accepting WAGs between them needs an administrator, and the client approved
// in the first one is pending again.
func TestWAGApproval_IssuerSwitchedMeanwhile(t *testing.T) {
	svc, db := setupAppTest(t)
	issuer := wagIssuer(t, db, false)
	app := pendingAgentOf(t, svc, "agent", issuer)
	_, others := wagApprovers(t, db)
	ran := betweenApprovalSteps(t, db, func() error {
		return db.Model(&models.TokenIssuer{}).Where("id = ?", issuer).Update("accept_wag", true).Error
	})
	_, err := svc.ApproveTokenBinding(app.ID, others["a user"])
	require.True(t, *ran)
	assert.ErrorIs(t, err, ErrWAGApprovalNeedsAdmin)
	assertStillPending(t, svc, app.ID)
}

// An agent in service stays approved when its issuer starts accepting WAGs:
// anybody who may switches it off and on. A rejected client of an agent that is
// flagged decides nothing.
func TestWAGApproval_InServiceIsUnchanged(t *testing.T) {
	svc, db := setupAppTest(t)
	app := pendingAgentOf(t, svc, "agent", wagIssuer(t, db, false))
	_, err := svc.ApproveTokenBinding(app.ID, 0)
	require.NoError(t, err)
	require.NoError(t, db.Model(&models.TokenIssuer{}).Where("1 = 1").Update("accept_wag", true).Error)
	_, others := wagApprovers(t, db)
	by := others["a user"]
	_, err = svc.SetAppActive(app.ID, false, by)
	require.NoError(t, err)
	require.NoError(t, svc.CheckAppActivation(storedApp(t, svc, app.ID), by))
	_, err = svc.SetAppActive(app.ID, true, by)
	require.NoError(t, err)
	assertApproved(t, svc, app.ID)

	rejected := pendingWAGAgent(t, svc, "rejected")
	require.NoError(t, db.Model(&models.AppTokenBinding{}).Where("app_id = ?", rejected.ID).Update("approval_status", models.TokenBindingRejected).Error)
	assert.NoError(t, svc.CheckAppActivation(storedApp(t, svc, rejected.ID), by))
}

// An agent of an issuer that accepts no WAGs, and an ordinary App of one that
// does, are approved as before, by nobody in particular too.
func TestWAGApproval_OthersAreUnchanged_SQLite_Postgres(t *testing.T) {
	forEachWAGEngine(t, func(t *testing.T, open func(t *testing.T) (*Service, *gorm.DB)) {
		svc, db := open(t)
		agent := pendingAgentOf(t, svc, "agent", wagIssuer(t, db, false))
		app := pendingAgentOf(t, svc, "app", wagIssuer(t, db, true))
		require.NoError(t, db.Table("apps").Where("id = ?", app.ID).
			Updates(map[string]interface{}{"kind": models.AppKindApp, "agent_status": ""}).Error)
		for _, id := range []uint{agent.ID, app.ID} {
			require.NoError(t, svc.CheckAppActivation(storedApp(t, svc, id), 0))
			_, err := svc.ApproveTokenBinding(id, 0)
			require.NoError(t, err)
			assertApproved(t, svc, id)
		}
	})
}

func storedApp(t *testing.T, svc *Service, appID uint) *models.App {
	t.Helper()
	app, err := svc.GetAppByID(appID)
	require.NoError(t, err)
	return app
}

// pendingMember stands in for a projects service that holds appID as an agent
// member awaiting approval.
type pendingMember struct {
	projects.Service
	projects.PendingAgentMembers
	approved int
	decided  bool // it no longer awaits approval for the service
}

func (p *pendingMember) Enabled() bool { return true }

func (p *pendingMember) PendingAgentApp(context.Context, uint) (bool, error) { return !p.decided, nil }

func (p *pendingMember) ApprovePendingAgentMember(context.Context, uint) error {
	p.approved++
	return nil
}

// A project's agent that registered with a WAG is no exception.
func TestWAGApproval_ProjectAgentNeedsAdmin(t *testing.T) {
	svc, db := setupAppTest(t)
	app := pendingWAGAgent(t, svc, "wag-agent")
	require.NoError(t, db.Model(&models.App{}).Where("id = ?", app.ID).UpdateColumn("managed_by_project", true).Error)
	member := &pendingMember{}
	svc.Projects = member
	admin, others := wagApprovers(t, db)
	for who, by := range others {
		_, err := svc.ApproveTokenBinding(app.ID, by)
		assert.ErrorIs(t, err, ErrWAGApprovalNeedsAdmin, who)
	}
	interruptedApproval(t, svc, app)
	for who, by := range others {
		_, err := svc.ApproveTokenBinding(app.ID, by)
		assert.ErrorIs(t, err, ErrWAGApprovalNeedsAdmin, "finishing it: "+who)
	}
	assert.Zero(t, member.approved)
	_, err := svc.ApproveTokenBinding(app.ID, admin)
	require.NoError(t, err)
	assert.Equal(t, 1, member.approved)
}

// Rejecting an agent that registered with a WAG revokes it and keeps its
// binding, rejected, so its client stays refused; deleting the App removes
// the binding, and the client may register again.
func TestRejectTokenBinding_WAGAgentIsKept(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, svc *Service, app *models.App){
		"waiting": func(*testing.T, *Service, *models.App) {},
		"suspended": func(t *testing.T, svc *Service, app *models.App) {
			_, err := svc.SetAgentStatus(app.ID, models.AgentStatusSuspended, 0)
			require.NoError(t, err)
		},
		"revoked": func(t *testing.T, svc *Service, app *models.App) {
			_, err := svc.SetAgentStatus(app.ID, models.AgentStatusRevoked, 0)
			require.NoError(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc, db := setupAppTest(t)
			app := pendingWAGAgent(t, svc, "wag-agent")
			prepare(t, svc, app)
			admin, _ := wagApprovers(t, db)

			require.NoError(t, svc.RejectTokenBinding(app.ID, admin))
			got := storedApp(t, svc, app.ID)
			assert.Equal(t, models.AgentStatusRevoked, got.AgentStatus)
			assert.False(t, got.IsActive)
			assert.False(t, got.Credential.Active)
			assert.NotContains(t, got.Metadata, AppGovernanceFlagsKey, "it awaits nothing")
			assert.Equal(t, models.TokenBindingRejected, tokenBindingStatus(t, db, app.ID))

			// It is final: no route approves it, and activating the App does not.
			_, err := svc.ApproveTokenBinding(app.ID, admin)
			assert.ErrorIs(t, err, ErrTokenBindingNotPending)
			assert.ErrorIs(t, svc.RejectTokenBinding(app.ID, admin), ErrTokenBindingNotPending)
			_, err = svc.SetAppActive(app.ID, true, admin)
			require.NoError(t, err)
			assert.Equal(t, models.TokenBindingRejected, tokenBindingStatus(t, db, app.ID))
			_, err = svc.SetAgentStatus(app.ID, models.AgentStatusActive, admin)
			assert.ErrorIs(t, err, models.ErrAgentRevoked)

			require.NoError(t, svc.DeleteApp(app.ID))
			_, err = models.GetAppTokenBinding(db, app.ID)
			assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
		})
	}
}

// An agent in use is not rejected, though its binding is still pending.
func TestRejectTokenBinding_WAGAgentInUse(t *testing.T) {
	svc, db := setupAppTest(t)
	app := pendingWAGAgent(t, svc, "wag-agent")
	require.NoError(t, db.Model(&models.App{}).Where("id = ?", app.ID).UpdateColumn("is_active", true).Error)
	require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", app.CredentialID).UpdateColumn("active", true).Error)

	assert.ErrorIs(t, svc.RejectTokenBinding(app.ID, 0), ErrAgentInUse)
	assert.Equal(t, models.TokenBindingPending, tokenBindingStatus(t, db, app.ID))
	assert.Equal(t, models.AgentStatusActive, storedApp(t, svc, app.ID).AgentStatus)
}

// A project's agent that the projects service does not hold as awaiting
// approval is not revoked past it, though its WAG binding is pending: it is
// refused, as its deletion is.
func TestRejectTokenBinding_WAGAgentOfAProject(t *testing.T) {
	svc, db := setupAppTest(t)
	app := pendingWAGAgent(t, svc, "wag-agent")
	require.NoError(t, db.Model(&models.App{}).Where("id = ?", app.ID).UpdateColumn("managed_by_project", true).Error)
	svc.Projects = &pendingMember{decided: true}
	admin, _ := wagApprovers(t, db)

	assert.ErrorIs(t, svc.RejectTokenBinding(app.ID, admin), projects.ErrManagedByProject)
	assert.Equal(t, models.TokenBindingPending, tokenBindingStatus(t, db, app.ID))
	assert.Equal(t, models.AgentStatusActive, storedApp(t, svc, app.ID).AgentStatus)
}
