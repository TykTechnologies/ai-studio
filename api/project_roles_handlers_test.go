package api

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// roleSpy is a projects service standing in for the Enterprise one, so the
// core project role gate and handler limits run in Community Edition, where
// a non-admin holds no grants: everything such a caller reaches on a project
// route comes from their project role. Methods the tested paths do not call
// panic through the nil embedded interface.
type roleSpy struct {
	projects.Service
	db      *gorm.DB
	roles   map[uint]map[uint]string // user id → project id → role
	updated []uint
}

func (s *roleSpy) Enabled() bool { return true }

func (s *roleSpy) RolesOf(_ context.Context, userID uint) (map[uint]string, error) {
	return s.roles[userID], nil
}

func (s *roleSpy) Get(_ context.Context, _ *models.User, id uint) (*models.Project, error) {
	var p models.Project
	if err := s.db.First(&p, id).Error; err != nil {
		return nil, projects.ErrNotFound
	}
	return &p, nil
}

func (s *roleSpy) Update(_ context.Context, _ *models.User, id uint, _ projects.ProjectInput) (*models.Project, error) {
	s.updated = append(s.updated, id)
	return s.Get(context.Background(), nil, id)
}

func (s *roleSpy) GetAssets(context.Context, *models.User, uint) ([]projects.Asset, error) {
	return nil, nil
}

// The project role route gate and handler limits (midsommar-clean-uise.40,
// .68), with the real authorization chain (TestMode off): a Lead and a
// Coordinator with no binding reach their own project as DESIGN section 10
// allows, are refused beyond their role (403), and get 404 on any other
// project; a user with no role is refused at the gate. The full matrix
// runs in Enterprise (_coretests/api/project_roles_entlink_test.go).
func TestProjectRoles_CoreGateAndLimits(t *testing.T) {
	api, _, member := setupAuthzAPI(t)
	db := api.service.DB
	mk := func(email string) *models.User {
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = email, email, "hash", true
		require.NoError(t, u.Create(db))
		return u
	}
	lead, coordinator := mk("lead@example.test"), mk("coordinator@example.test")
	own := &models.Project{Name: "Own", BudgetCode: "OWN-1"}
	other := &models.Project{Name: "Other", BudgetCode: "OTH-1"}
	require.NoError(t, db.Create(own).Error)
	require.NoError(t, db.Create(other).Error)
	llm := &models.LLM{Name: "Not entitled", Vendor: models.OPENAI, Active: true, PrivacyScore: 10}
	require.NoError(t, db.Create(llm).Error)

	spy := &roleSpy{db: db, roles: map[uint]map[uint]string{
		lead.ID:        {own.ID: authz.ProjectLead},
		coordinator.ID: {own.ID: authz.ProjectCoordinator},
	}}
	api.service.Projects = spy

	ownPath := "/api/v1/projects/" + strconv.FormatUint(uint64(own.ID), 10)
	otherPath := "/api/v1/projects/" + strconv.FormatUint(uint64(other.ID), 10)
	patch := func(attrs map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{"data": map[string]interface{}{"type": "projects", "attributes": attrs}}
	}
	do := func(method, path string, body interface{}, as *models.User) (int, string) {
		w := apitest.PerformAuthRequest(api.router, method, path, body, as.APIKey)
		return w.Code, w.Body.String()
	}
	code := func(t *testing.T, body string) string {
		t.Helper()
		return decodeErrorCode(t, []byte(body))
	}

	t.Run("role holders read their own project", func(t *testing.T) {
		for _, as := range []*models.User{lead, coordinator} {
			got, body := do("GET", ownPath, nil, as)
			assert.Equal(t, http.StatusOK, got, "%s: %s", as.Email, body)
		}
	})

	t.Run("another project is not found", func(t *testing.T) {
		for _, as := range []*models.User{lead, coordinator} {
			got, body := do("GET", otherPath, nil, as)
			assert.Equal(t, http.StatusNotFound, got, "%s: %s", as.Email, body)
		}
		// The Lead passes the gate (Lead somewhere) and finds no project;
		// the Coordinator holds no Lead role anywhere, so the gate refuses.
		got, body := do("PATCH", otherPath, patch(map[string]interface{}{"default_member_allocation": 5}), lead)
		assert.Equal(t, http.StatusNotFound, got, body)
		got, body = do("PATCH", otherPath, patch(map[string]interface{}{"default_member_allocation": 5}), coordinator)
		assert.Equal(t, http.StatusForbidden, got, body)
	})

	t.Run("no role, no binding: refused at the gate", func(t *testing.T) {
		got, body := do("GET", ownPath, nil, member)
		assert.Equal(t, http.StatusForbidden, got, body)
		assert.Equal(t, authz.CodePermissionDenied, code(t, body))
	})

	t.Run("a Coordinator cannot do a Lead's work", func(t *testing.T) {
		got, body := do("PATCH", ownPath, patch(map[string]interface{}{"default_member_allocation": 5}), coordinator)
		assert.Equal(t, http.StatusForbidden, got, body)
		got, body = do("PUT", ownPath+"/assets", map[string]interface{}{"data": []interface{}{}}, coordinator)
		assert.Equal(t, http.StatusForbidden, got, body)
		got, body = do("PUT", ownPath+"/roles", map[string]interface{}{"data": []interface{}{}}, coordinator)
		assert.Equal(t, http.StatusForbidden, got, body)
	})

	t.Run("a Coordinator invites at the default allocation", func(t *testing.T) {
		got, body := do("POST", ownPath+"/invites", map[string]interface{}{"data": map[string]interface{}{"user_id": member.ID, "allocation": 10}}, coordinator)
		assert.Equal(t, http.StatusForbidden, got, body)
		assert.Equal(t, authz.CodeProjectRoleLimit, code(t, body))
	})

	t.Run("a Coordinator cannot set a member's allocation", func(t *testing.T) {
		path := ownPath + "/members/" + strconv.FormatUint(uint64(member.ID), 10)
		for _, attrs := range []map[string]interface{}{{"allocation": 40}, {"use_default": true}} {
			got, body := do("PATCH", path, map[string]interface{}{"data": attrs}, coordinator)
			assert.Equal(t, http.StatusForbidden, got, "%v: %s", attrs, body)
			assert.Equal(t, authz.CodeProjectRoleLimit, code(t, body), "%v", attrs)
		}
	})

	t.Run("a Lead changes only the default member allocation", func(t *testing.T) {
		got, body := do("PATCH", ownPath, patch(map[string]interface{}{"name": "Renamed"}), lead)
		assert.Equal(t, http.StatusForbidden, got, body)
		assert.Equal(t, authz.CodeProjectRoleLimit, code(t, body))
		assert.Empty(t, spy.updated)

		got, body = do("PATCH", ownPath, patch(map[string]interface{}{"default_member_allocation": 5}), lead)
		assert.Equal(t, http.StatusOK, got, body)
		assert.Equal(t, []uint{own.ID}, spy.updated)
	})

	t.Run("a Lead adds only assets they are entitled to", func(t *testing.T) {
		asset := projects.Asset{Type: models.ProjectAssetLLM, ID: strconv.FormatUint(uint64(llm.ID), 10)}
		got, body := do("PUT", ownPath+"/assets", map[string]interface{}{"data": []projects.Asset{asset}}, lead)
		assert.Equal(t, http.StatusForbidden, got, body)
		assert.Equal(t, authz.CodeProjectRoleLimit, code(t, body))
		assert.Contains(t, body, "Not entitled", "the refusal names the asset")
	})
}
