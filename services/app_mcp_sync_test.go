package services

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// grantSyncs records whether the App could be used at each SyncAppGrants.
type grantSyncs struct {
	tykmcp.Service
	s      *Service
	usable []bool
}

func (g *grantSyncs) SyncAppGrants(_ context.Context, appID uint) error {
	var app models.App
	if err := g.s.DB.Preload("Credential").First(&app, appID).Error; err != nil {
		return err
	}
	g.usable = append(g.usable, app.AgentUsable() && app.IsActive && app.Credential.Active)
	return nil
}

// Every change of whether an App may be used is followed by a sync of its
// MCP grants, once it is saved.
func TestAppAccessChanges_SyncTheMCPGrants(t *testing.T) {
	s, db := setupAppTest(t)
	owner := createTestAppUser(t, s, "owner@example.com", "Owner")
	app := &models.App{Name: "A", UserID: owner.ID}
	require.NoError(t, app.Create(db))
	require.NoError(t, app.ActivateCredential(db))
	syncs := &grantSyncs{s: s}
	s.TykMCP = syncs

	setActive := func(v bool) {
		_, err := s.SetAppActive(app.ID, v, 1)
		require.NoError(t, err)
	}
	setActive(false)
	setActive(false) // no change
	setActive(true)
	assert.Equal(t, []bool{false, true}, syncs.usable)

	syncs.usable = nil
	require.NoError(t, s.DeactivateCredential(app.CredentialID))
	require.NoError(t, s.ActivateCredential(app.CredentialID))
	cred, err := s.GetCredentialByID(app.CredentialID)
	require.NoError(t, err)
	cred.Active = false
	require.NoError(t, s.UpdateCredential(cred))
	require.NoError(t, s.UpdateCredential(cred)) // off again, no change
	cred.Active = true
	require.NoError(t, s.UpdateCredential(cred))
	assert.Equal(t, []bool{false, true, false, false, true}, syncs.usable)

	// A new secret changes no access, so nobody waits for Tyk.
	syncs.usable = nil
	cred, err = s.GetCredentialByID(app.CredentialID)
	require.NoError(t, err)
	cred.Secret = "another-secret"
	require.NoError(t, s.UpdateCredential(cred))
	cred.Secret = "a-third-secret"
	require.NoError(t, s.rotateCredential(cred))
	assert.Empty(t, syncs.usable)

	syncs.usable = nil
	_, err = s.SetUserDisabled(owner.ID+1, owner.ID, true)
	require.NoError(t, err)
	assert.Equal(t, []bool{false}, syncs.usable)

	require.NoError(t, s.ActivateCredential(app.CredentialID))
	syncs.usable = nil
	require.NoError(t, s.DeleteCredential(app.CredentialID))
	assert.Equal(t, []bool{false}, syncs.usable)

	other := &models.App{Name: "B", UserID: owner.ID}
	require.NoError(t, other.Create(db))
	require.NoError(t, other.ActivateCredential(db))
	syncs.usable = nil
	require.NoError(t, s.DeleteUser(owner))
	assert.Equal(t, []bool{false, false}, syncs.usable, "both of the owner's apps")
}

// Each change syncs once, and finds the App as the change leaves it: an agent
// member's key goes on before its status, and the sync waits for both.
func TestMemberAppAccessChanges_SyncTheMCPGrants(t *testing.T) {
	ctx := context.Background()
	for name, member := range map[string]func(t *testing.T) (*Service, *models.App){
		"a person": func(t *testing.T) (*Service, *models.App) {
			s, app, _, _ := memberAppFixture(t)
			return s, app
		},
		"an agent": func(t *testing.T) (*Service, *models.App) {
			s, _ := setupAppTest(t)
			return s, agentMemberApp(t, s, "agent-lead@example.test", "FLT-MCP")
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, app := member(t)
			syncs := &grantSyncs{s: s}
			s.TykMCP = syncs
			require.NoError(t, s.SetMemberAppActive(ctx, app.ID, false, models.CredentialSuspendedMembership))
			require.NoError(t, s.SetMemberAppActive(ctx, app.ID, true, ""))
			assert.Equal(t, []bool{false, true}, syncs.usable)
		})
	}

	s, _ := setupAppTest(t)
	app := agentMemberApp(t, s, "agent-lead@example.test", "FLT-MCP")
	syncs := &grantSyncs{s: s}
	s.TykMCP = syncs
	require.NoError(t, s.RevokeMemberAgent(ctx, app.ID))
	assert.Equal(t, []bool{false}, syncs.usable)
}

// An agent that is not a project member.
func TestAgentStatusChanges_SyncTheMCPGrants(t *testing.T) {
	s, db := setupAppTest(t)
	owner := createTestAppUser(t, s, "owner@example.com", "Owner")
	app := &models.App{Name: "A", UserID: owner.ID, Kind: models.AppKindAgent}
	require.NoError(t, app.Create(db))
	require.NoError(t, app.ActivateCredential(db))
	syncs := &grantSyncs{s: s}
	s.TykMCP = syncs
	for _, status := range []string{models.AgentStatusSuspended, models.AgentStatusActive, models.AgentStatusRevoked} {
		_, err := s.SetAgentStatus(app.ID, status, owner.ID)
		require.NoError(t, err)
	}
	assert.Equal(t, []bool{false, true, false}, syncs.usable)
}

// A suspension that failed half way can leave the key on. Reactivating the
// agent then switches no key, but its grants may have been closed meanwhile.
func TestAgentStatusChanges_ReactivationWithTheKeyOnSyncs(t *testing.T) {
	s, db := setupAppTest(t)
	owner := createTestAppUser(t, s, "owner@example.com", "Owner")
	app := &models.App{Name: "A", UserID: owner.ID, Kind: models.AppKindAgent}
	require.NoError(t, app.Create(db))
	require.NoError(t, app.ActivateCredential(db))
	require.NoError(t, models.SetAgentStatus(db, app.ID, models.AgentStatusSuspended))
	syncs := &grantSyncs{s: s}
	s.TykMCP = syncs
	_, err := s.SetAgentStatus(app.ID, models.AgentStatusActive, owner.ID)
	require.NoError(t, err)
	assert.Equal(t, []bool{true}, syncs.usable)
}

// tokensAtSync records, at each SyncAppGrants, the App's MCP OAuth tokens
// and how long the call may take.
type tokensAtSync struct {
	tykmcp.Service
	s         *Service
	tokens    []int64
	deadlines []time.Time
}

func (g *tokensAtSync) SyncAppGrants(ctx context.Context, appID uint) error {
	var n int64
	if err := g.s.DB.Model(&models.AccessToken{}).Where("app_id = ?", appID).Count(&n).Error; err != nil {
		return err
	}
	deadline, _ := ctx.Deadline()
	g.tokens, g.deadlines = append(g.tokens, n), append(g.deadlines, deadline)
	return nil
}

// Tyk may be slow: every change that ends an App's access ends its OAuth
// tokens first, and a change of several Apps waits for Tyk only once.
func TestAppAccessChanges_AskTykLast(t *testing.T) {
	for name, change := range map[string]func(*Service, *models.User, *models.App) error{
		"App switched off": func(s *Service, _ *models.User, a *models.App) error {
			_, err := s.SetAppActive(a.ID, false, 1)
			return err
		},
		"App's key switched off": func(s *Service, _ *models.User, a *models.App) error { return s.DeactivateAppCredential(a.ID) },
		"App deleted":            func(s *Service, _ *models.User, a *models.App) error { return s.DeleteApp(a.ID) },
		"credential switched off": func(s *Service, _ *models.User, a *models.App) error {
			return s.DeactivateCredential(a.CredentialID)
		},
		"credential saved as off": func(s *Service, _ *models.User, a *models.App) error {
			cred, err := s.GetCredentialByID(a.CredentialID)
			if err != nil {
				return err
			}
			cred.Active = false
			return s.UpdateCredential(cred)
		},
		"credential deleted": func(s *Service, _ *models.User, a *models.App) error { return s.DeleteCredential(a.CredentialID) },
		"user disabled": func(s *Service, u *models.User, _ *models.App) error {
			_, err := s.SetUserDisabled(u.ID+100, u.ID, true)
			return err
		},
		"user deleted": func(s *Service, u *models.User, _ *models.App) error { return s.DeleteUser(u) },
	} {
		t.Run(name, func(t *testing.T) {
			s, db := setupAppTest(t)
			owner := createTestAppUser(t, s, "owner@example.com", "Owner")
			var apps []*models.App
			for _, n := range []string{"A", "B"} {
				app := &models.App{Name: n, UserID: owner.ID}
				require.NoError(t, app.Create(db))
				require.NoError(t, app.ActivateCredential(db))
				_, _, err := NewAccessTokenService(db).CreateAccessToken(CreateAccessTokenArgs{
					ClientID: "client", UserID: owner.ID, Scope: "mcp", ExpiresIn: time.Hour, AppID: &app.ID,
				})
				require.NoError(t, err)
				apps = append(apps, app)
			}
			syncs := &tokensAtSync{s: s}
			s.TykMCP = syncs
			require.NoError(t, change(s, owner, apps[0]))

			want := []int64{0}
			if name == "user disabled" || name == "user deleted" {
				want = []int64{0, 0}
			}
			require.Equal(t, want, syncs.tokens)
			for _, d := range syncs.deadlines {
				assert.False(t, d.IsZero(), "the wait for Tyk is bounded")
				assert.Equal(t, syncs.deadlines[0], d, "for all Apps together")
			}
		})
	}
}
