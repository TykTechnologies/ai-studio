package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// enabledProjects stands in for the Enterprise projects service: the chat
// project checks read memberships from the database themselves.
type enabledProjects struct{ projects.Service }

func (enabledProjects) Enabled() bool { return true }

// disabledProjects is the projects service without the Enterprise feature,
// as the Community Edition stub answers. Set explicitly: an Enterprise build
// registers the real service, which a nil Projects falls back to.
type disabledProjects struct{ projects.Service }

func (disabledProjects) Enabled() bool { return false }

type chatProjectFixture struct {
	api      *API
	user     *models.User
	other    *models.User
	record   *models.ChatHistoryRecord
	active   uint // the user is an active member
	stranger uint // the user is not a member
	paused   uint // the user's membership is suspended
	archived uint // an archived project the user is a member of
	left     uint // the user was removed
}

func newChatProjectFixture(t *testing.T) *chatProjectFixture {
	t.Helper()
	api, db := setupTestAPI(t)
	mk := func(email string) *models.User {
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = email, email, "hash", true
		require.NoError(t, u.Create(db))
		return u
	}
	f := &chatProjectFixture{api: api, user: mk("chatter@example.test"), other: mk("other@example.test")}
	project := func(code, status string) uint {
		p := models.Project{Name: code, BudgetCode: code, Status: status}
		require.NoError(t, db.Create(&p).Error)
		return p.ID
	}
	member := func(projectID uint, status string) {
		require.NoError(t, db.Create(&models.ProjectMember{ProjectID: projectID, UserID: f.user.ID, Status: status}).Error)
	}
	f.active = project("ACT-1", models.ProjectStatusActive)
	member(f.active, models.ProjectMemberActive)
	f.stranger = project("OTH-1", models.ProjectStatusActive)
	f.paused = project("SUS-1", models.ProjectStatusActive)
	member(f.paused, models.ProjectMemberSuspended)
	f.archived = project("ARC-1", models.ProjectStatusArchived)
	member(f.archived, models.ProjectMemberActive)
	f.left = project("LFT-1", models.ProjectStatusActive)
	member(f.left, models.ProjectMemberRemoved)

	f.record = &models.ChatHistoryRecord{SessionID: "sess-1", ChatID: 1, UserID: f.user.ID, Name: "chat"}
	require.NoError(t, f.record.Create(db))
	return f
}

func (f *chatProjectFixture) put(t *testing.T, key, sessionID string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.PerformAuthRequest(f.api.router, "PUT", "/common/chat-sessions/"+sessionID+"/project", body, key)
}

func (f *chatProjectFixture) stored(t *testing.T) *uint {
	t.Helper()
	var r models.ChatHistoryRecord
	require.NoError(t, f.api.service.DB.First(&r, f.record.ID).Error)
	return r.ProjectID
}

func errorCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Errors []struct {
			Code string `json:"code"`
		} `json:"errors"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	require.NotEmpty(t, body.Errors, w.Body.String())
	return body.Errors[0].Code
}

// A session is charged to one of the caller's active memberships, read back
// by GET, and cleared with null; any other project is refused and leaves the
// session as it was.
func TestChatSessionProject_Select(t *testing.T) {
	f := newChatProjectFixture(t)
	f.api.service.Projects = enabledProjects{}

	w := f.put(t, f.user.APIKey, "sess-1", map[string]any{"project_id": f.active})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotNil(t, f.stored(t))
	assert.Equal(t, f.active, *f.stored(t))

	g := apitest.PerformAuthRequest(f.api.router, "GET", "/common/chat-sessions/sess-1/project", nil, f.user.APIKey)
	require.Equal(t, http.StatusOK, g.Code, g.Body.String())
	var body ChatSessionProjectBody
	require.NoError(t, json.Unmarshal(g.Body.Bytes(), &body))
	require.NotNil(t, body.Data.ProjectID)
	assert.Equal(t, f.active, *body.Data.ProjectID)

	for _, tc := range []struct {
		name    string
		project uint
		code    projects.Code
	}{
		{"not a member", f.stranger, projects.CodeProjectNotAllowed},
		{"removed", f.left, projects.CodeProjectNotAllowed},
		{"unknown", 999999, projects.CodeProjectNotAllowed},
		{"suspended", f.paused, projects.CodeMembershipSuspended},
		{"archived", f.archived, projects.CodeProjectArchived},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := f.put(t, f.user.APIKey, "sess-1", map[string]any{"project_id": tc.project})
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			assert.Equal(t, string(tc.code), errorCode(t, w))
			assert.Equal(t, f.active, *f.stored(t), "a refused selection leaves the session's project")
		})
	}

	w = f.put(t, f.user.APIKey, "sess-1", map[string]any{"project_id": nil})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Nil(t, f.stored(t))
}

// Another user's session, or an unknown one, is not found.
func TestChatSessionProject_OwnSessionOnly(t *testing.T) {
	f := newChatProjectFixture(t)
	f.api.service.Projects = enabledProjects{}
	w := f.put(t, f.other.APIKey, "sess-1", map[string]any{"project_id": nil})
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	w = apitest.PerformAuthRequest(f.api.router, "GET", "/common/chat-sessions/sess-1/project", nil, f.other.APIKey)
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	w = f.put(t, f.user.APIKey, "no-such-session", map[string]any{"project_id": nil})
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}

// Community Edition refuses a project (402) and accepts none: sessions
// without a project behave as today.
func TestChatSessionProject_Community(t *testing.T) {
	f := newChatProjectFixture(t)
	f.api.service.Projects = disabledProjects{}
	w := f.put(t, f.user.APIKey, "sess-1", map[string]any{"project_id": f.active})
	require.Equal(t, http.StatusPaymentRequired, w.Code, w.Body.String())
	assert.Nil(t, f.stored(t))
	w = f.put(t, f.user.APIKey, "sess-1", map[string]any{"project_id": nil})
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// A chat turn is charged to the session's project while the membership
// holds; after the user leaves (or is suspended, or the project is
// archived) the turn is charged to no project.
func TestChatSessionProject_ChargedPerTurn(t *testing.T) {
	f := newChatProjectFixture(t)
	f.api.service.Projects = enabledProjects{}
	svc, db, ctx := f.api.service, f.api.service.DB, context.Background()

	assert.Nil(t, svc.ChatSessionProject(ctx, f.user.ID, "sess-1"), "no project selected")
	require.Equal(t, http.StatusOK, f.put(t, f.user.APIKey, "sess-1", map[string]any{"project_id": f.active}).Code)
	got := svc.ChatSessionProject(ctx, f.user.ID, "sess-1")
	require.NotNil(t, got)
	assert.Equal(t, f.active, *got)

	require.NoError(t, db.Model(&models.ProjectMember{}).Where("project_id = ? AND user_id = ?", f.active, f.user.ID).
		Update("status", models.ProjectMemberRemoved).Error)
	assert.Nil(t, svc.ChatSessionProject(ctx, f.user.ID, "sess-1"), "a removed member's turn is charged to no project")
	assert.Equal(t, f.active, *f.stored(t), "the selection stays")

	f.api.service.Projects = disabledProjects{} // Community Edition
	require.NoError(t, db.Model(&models.ProjectMember{}).Where("project_id = ? AND user_id = ?", f.active, f.user.ID).
		Update("status", models.ProjectMemberActive).Error)
	assert.Nil(t, svc.ChatSessionProject(ctx, f.user.ID, "sess-1"), "Community Edition charges no project")
}

// Creating a v2 session with a project the caller is not in is refused
// before any session starts.
func TestChatSessionProject_CreateV2Refused(t *testing.T) {
	f := newChatProjectFixture(t)
	f.api.service.Projects = enabledProjects{}
	// The chat is given to a team the user is in (Enterprise checks the
	// chat entitlement first), so the refusal is the project's.
	team := &models.Group{Name: "room team"}
	require.NoError(t, f.api.service.DB.Create(team).Error)
	require.NoError(t, f.api.service.AddUserToGroup(f.user.ID, team.ID))
	chat := &models.Chat{Name: "room", Groups: []models.Group{*team}}
	require.NoError(t, f.api.service.DB.Create(chat).Error)
	var before int64
	require.NoError(t, f.api.service.DB.Model(&models.ChatHistoryRecord{}).Count(&before).Error)

	w := apitest.PerformAuthRequest(f.api.router, "POST", "/common/chat/"+uintStr(chat.ID)+"/sessions", map[string]any{"project_id": f.stranger}, f.user.APIKey)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Equal(t, string(projects.CodeProjectNotAllowed), errorCode(t, w))
	var after int64
	require.NoError(t, f.api.service.DB.Model(&models.ChatHistoryRecord{}).Count(&after).Error)
	assert.Equal(t, before, after, "no session was created")
}
