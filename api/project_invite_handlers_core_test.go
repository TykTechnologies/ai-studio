package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// inviteSpy is a projects service standing in for the Enterprise one, so
// the core invite handlers' own logic (validation, name enrichment, the
// portal view) can be tested in Community Edition. Methods the handlers do
// not call panic through the nil embedded interface.
type inviteSpy struct {
	projects.Service
	db        *gorm.DB
	invites   []models.ProjectInvite
	gotInvite *projects.InviteInput
	gotStatus string
	declined  []uint
	resent    []uint
	revoked   []uint
}

func (s *inviteSpy) Enabled() bool { return true }

// RolesOf: no project roles; the authz middleware asks on every request.
func (s *inviteSpy) RolesOf(context.Context, uint) (map[uint]string, error) { return nil, nil }

func (s *inviteSpy) Get(_ context.Context, _ *models.User, id uint) (*models.Project, error) {
	var p models.Project
	if err := s.db.First(&p, id).Error; err != nil {
		return nil, projects.ErrNotFound
	}
	return &p, nil
}

func (s *inviteSpy) ListInvites(_ context.Context, _ *models.User, _ uint, status string) ([]models.ProjectInvite, error) {
	s.gotStatus = status
	return s.invites, nil
}

func (s *inviteSpy) Invite(_ context.Context, _ *models.User, projectID uint, in projects.InviteInput) (*models.ProjectInvite, error) {
	s.gotInvite = &in
	inv := s.invites[0]
	inv.ProjectID = projectID
	return &inv, nil
}

func (s *inviteSpy) ResendInvite(_ context.Context, _ *models.User, id uint) (*models.ProjectInvite, error) {
	s.resent = append(s.resent, id)
	return &s.invites[0], nil
}

func (s *inviteSpy) RevokeInvite(_ context.Context, _ *models.User, id uint) error {
	s.revoked = append(s.revoked, id)
	return nil
}

func (s *inviteSpy) MyInvites(_ context.Context, _ *models.User) ([]models.ProjectInvite, error) {
	return s.invites, nil
}

func (s *inviteSpy) DeclineInvite(_ context.Context, _ *models.User, id uint) error {
	s.declined = append(s.declined, id)
	return nil
}

type inviteFixture struct {
	api              *API
	spy              *inviteSpy
	caller           *models.User
	inviter, invitee *models.User
	apollo, gemini   *models.Project
}

func newInviteFixture(t *testing.T) *inviteFixture {
	t.Helper()
	api, db := setupTestAPI(t)
	mkUser := func(email, name string) *models.User {
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = email, name, "hash", true
		require.NoError(t, u.Create(db))
		return u
	}
	f := &inviteFixture{api: api}
	f.caller = mkUser("caller@example.test", "Caller")
	f.inviter = mkUser("ada@example.test", "Ada")
	f.invitee = mkUser("bea@example.test", "Bea")
	f.apollo = &models.Project{Name: "Apollo", BudgetCode: "APL-1"}
	f.gemini = &models.Project{Name: "Gemini", BudgetCode: "GEM-1"}
	require.NoError(t, db.Create(f.apollo).Error)
	require.NoError(t, db.Create(f.gemini).Error)
	require.NoError(t, db.Create(&models.ProjectAsset{ProjectID: f.apollo.ID, AssetType: models.ProjectAssetLLM, AssetID: "7"}).Error)

	uid := f.invitee.ID
	exp := time.Now().Add(14 * 24 * time.Hour).UTC()
	f.spy = &inviteSpy{db: db, invites: []models.ProjectInvite{
		{ID: 11, ProjectID: f.apollo.ID, UserID: &uid, Status: models.ProjectInvitePending, InvitedBy: f.inviter.ID, ExpiresAt: exp},
		{ID: 12, ProjectID: f.gemini.ID, Email: "new@example.test", Status: models.ProjectInvitePending, InvitedBy: f.inviter.ID, ExpiresAt: exp},
	}}
	api.service.Projects = f.spy
	return f
}

func (f *inviteFixture) do(t *testing.T, method, path string, body interface{}) (int, []byte) {
	t.Helper()
	w := apitest.PerformAuthRequest(f.api.router, method, path, body, f.caller.APIKey)
	return w.Code, w.Body.Bytes()
}

func decodeInvites(t *testing.T, b []byte) []ProjectInviteView {
	t.Helper()
	var out ProjectInvitesBody
	require.NoError(t, json.Unmarshal(b, &out), string(b))
	return out.Data
}

func TestProjectInviteHandlers_CreateValidatesExpiry(t *testing.T) {
	f := newInviteFixture(t)
	path := "/api/v1/projects/" + uintStr(f.apollo.ID) + "/invites"

	for _, d := range []int{0, -1, 91} {
		code, body := f.do(t, "POST", path, map[string]any{"data": map[string]any{"email": "x@example.test", "expires_in_days": d}})
		assert.Equal(t, http.StatusBadRequest, code, "%d: %s", d, body)
		assert.Contains(t, string(body), "expires_in_days must be between 1 and 90")
	}
	assert.Nil(t, f.spy.gotInvite, "refused before the service")

	code, body := f.do(t, "POST", path, "not json")
	assert.Equal(t, http.StatusBadRequest, code, string(body))
	assert.Nil(t, f.spy.gotInvite)

	alloc := 25.0
	code, body = f.do(t, "POST", path, map[string]any{"data": map[string]any{"user_id": f.invitee.ID, "allocation": alloc, "expires_in_days": 30}})
	require.Equal(t, http.StatusCreated, code, string(body))
	require.NotNil(t, f.spy.gotInvite)
	assert.Equal(t, 30*24*time.Hour, f.spy.gotInvite.ExpiresIn)
	assert.Equal(t, f.invitee.ID, *f.spy.gotInvite.UserID)
	assert.Equal(t, alloc, *f.spy.gotInvite.Allocation)

	var one ProjectInviteBody
	require.NoError(t, json.Unmarshal(body, &one))
	assert.Equal(t, "Apollo", one.Data.ProjectName)
	assert.Equal(t, "APL-1", one.Data.BudgetCode)
	assert.Equal(t, "Ada", one.Data.InvitedByName)
	assert.Equal(t, "Bea", one.Data.UserName)
	assert.Equal(t, "bea@example.test", one.Data.UserEmail)

	// Omitted expiry leaves the service default.
	code, _ = f.do(t, "POST", path, map[string]any{"data": map[string]any{"email": "y@example.test"}})
	require.Equal(t, http.StatusCreated, code)
	assert.Zero(t, f.spy.gotInvite.ExpiresIn)
	assert.Equal(t, "y@example.test", f.spy.gotInvite.Email)
}

func TestProjectInviteHandlers_ListEnrichesNames(t *testing.T) {
	f := newInviteFixture(t)
	code, body := f.do(t, "GET", "/api/v1/projects/"+uintStr(f.apollo.ID)+"/invites?status=pending", nil)
	require.Equal(t, http.StatusOK, code, string(body))
	assert.Equal(t, "pending", f.spy.gotStatus)
	got := decodeInvites(t, body)
	require.Len(t, got, 2)
	assert.Equal(t, "Apollo", got[0].ProjectName)
	assert.Equal(t, "Bea", got[0].UserName, "the admin view names the invited account")
	assert.Equal(t, "Gemini", got[1].ProjectName)
	assert.Equal(t, "GEM-1", got[1].BudgetCode)
	assert.Equal(t, "new@example.test", got[1].Email)
	assert.Empty(t, got[1].UserName, "an email invite has no account")
	assert.Equal(t, "Ada", got[1].InvitedByName)
	assert.NotContains(t, string(body), `"assets"`, "admin views carry no assets")

	code, _ = f.do(t, "GET", "/api/v1/projects/99999/invites", nil)
	assert.Equal(t, http.StatusNotFound, code)
}

func TestProjectInviteHandlers_ResendRevokeLoadTheInvite(t *testing.T) {
	f := newInviteFixture(t)
	db := f.api.service.DB
	inv := models.ProjectInvite{ProjectID: f.apollo.ID, Email: "z@example.test", Status: models.ProjectInvitePending, InvitedBy: f.inviter.ID, ExpiresAt: time.Now().Add(time.Hour)}
	require.NoError(t, db.Create(&inv).Error)
	orphan := models.ProjectInvite{ProjectID: 99999, Email: "o@example.test", Status: models.ProjectInvitePending, InvitedBy: f.inviter.ID, ExpiresAt: time.Now().Add(time.Hour)}
	require.NoError(t, db.Create(&orphan).Error)

	code, body := f.do(t, "POST", "/api/v1/project-invites/"+uintStr(inv.ID)+"/resend", nil)
	require.Equal(t, http.StatusOK, code, string(body))
	assert.Equal(t, []uint{inv.ID}, f.spy.resent)

	code, _ = f.do(t, "DELETE", "/api/v1/project-invites/"+uintStr(inv.ID), nil)
	assert.Equal(t, http.StatusNoContent, code)
	assert.Equal(t, []uint{inv.ID}, f.spy.revoked)

	// A missing invite, or one whose project is gone, is a 404 before the
	// service is asked.
	for _, id := range []uint{99999, orphan.ID} {
		code, _ = f.do(t, "POST", "/api/v1/project-invites/"+uintStr(id)+"/resend", nil)
		assert.Equal(t, http.StatusNotFound, code, "invite %d", id)
		code, _ = f.do(t, "DELETE", "/api/v1/project-invites/"+uintStr(id), nil)
		assert.Equal(t, http.StatusNotFound, code, "invite %d", id)
	}
	assert.Len(t, f.spy.resent, 1)
	assert.Len(t, f.spy.revoked, 1)

	code, _ = f.do(t, "DELETE", "/api/v1/project-invites/abc", nil)
	assert.Equal(t, http.StatusBadRequest, code)
}

func TestProjectInviteHandlers_PortalInbox(t *testing.T) {
	f := newInviteFixture(t)
	code, body := f.do(t, "GET", "/common/project-invites", nil)
	require.Equal(t, http.StatusOK, code, string(body))
	var inbox ProjectInboxBody
	require.NoError(t, json.Unmarshal(body, &inbox), string(body))
	got := inbox.Data
	require.Len(t, got, 2)

	assert.Equal(t, "Apollo", got[0].ProjectName)
	assert.Equal(t, "Ada", got[0].InvitedByName)
	assert.Equal(t, []projects.Asset{{Type: models.ProjectAssetLLM, ID: "7"}}, stripAssetNames(got[0].Assets), "what joining gives")
	assert.Empty(t, got[0].UserName, "the portal hides the invitee's own account")
	assert.Empty(t, got[0].UserEmail)
	assert.NotNil(t, got[1].Assets, "a project without assets lists none, not null")
	assert.Empty(t, got[1].Assets)
	assert.Contains(t, string(body), `"assets":[]`)
}

func TestProjectInviteHandlers_Decline(t *testing.T) {
	f := newInviteFixture(t)
	code, _ := f.do(t, "POST", "/common/project-invites/12/decline", nil)
	assert.Equal(t, http.StatusNoContent, code)
	assert.Equal(t, []uint{12}, f.spy.declined)

	code, _ = f.do(t, "POST", "/common/project-invites/abc/decline", nil)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Len(t, f.spy.declined, 1)
}

func stripAssetNames(in []projects.Asset) []projects.Asset {
	out := make([]projects.Asset, 0, len(in))
	for _, a := range in {
		out = append(out, projects.Asset{Type: a.Type, ID: a.ID})
	}
	return out
}
