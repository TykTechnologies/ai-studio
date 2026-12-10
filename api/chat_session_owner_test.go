package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	gotest "testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/group_access"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// groupFiltering turns on group-based access in either edition, as
// Enterprise does: a user may open the chats their groups are given.
type groupFiltering struct {
	group_access.Service
}

func (groupFiltering) IsFilteringEnabled() bool { return true }

type chatOwnerFixture struct {
	a        *API
	owner    *models.User
	other    *models.User
	outsider *models.User
	chat     *models.Chat
	toolID   uint
	router   func(*models.User) *gin.Engine
}

func newChatOwnerFixture(t *gotest.T) *chatOwnerFixture {
	t.Helper()
	os.Setenv("ENVIRONMENT", "test")
	os.Setenv("ENABLE_ANALYTICS", "false")
	t.Cleanup(func() { os.Unsetenv("ENVIRONMENT"); os.Unsetenv("ENABLE_ANALYTICS") })
	gin.SetMode(gin.TestMode)

	db := apitest.SetupTestDB(t)
	service := apitest.SetupTestService(db)
	config := apitest.SetupTestAuthConfig(db, service)
	authService := apitest.SetupTestAuthService(db, service)
	a := NewAPI(service, true, authService, config, nil, emptyFile, nil)

	owner := &models.User{Email: "owner@test.com", Name: "Owner", EmailVerified: true, ShowChat: true}
	require.NoError(t, owner.Create(db))
	other := &models.User{Email: "other@test.com", Name: "Other", EmailVerified: true, ShowChat: true}
	require.NoError(t, other.Create(db))
	outsider := &models.User{Email: "outsider@test.com", Name: "Outsider", EmailVerified: true, ShowChat: true}
	require.NoError(t, outsider.Create(db))

	group := &models.Group{Name: "Chatters"}
	require.NoError(t, group.Create(db))
	require.NoError(t, service.AddUserToGroup(owner.ID, group.ID))
	require.NoError(t, service.AddUserToGroup(other.ID, group.ID))
	service.GroupAccessService = groupFiltering{Service: group_access.NewService(db)}

	chat := &models.Chat{
		LLM:         &models.LLM{Name: "Dummy LLM", Vendor: models.MOCK_VENDOR, Active: true},
		LLMSettings: &models.LLMSettings{ModelName: "dummy"},
		Name:        "Owned Chat",
		Groups:      []models.Group{*group},
	}
	require.NoError(t, chat.Create(db))

	// A tool that exists, so the tool route reaches the session check.
	require.NoError(t, models.GetOrCreateDefaultClientTools(db))
	var tool models.Tool
	require.NoError(t, db.Where("tool_type = ?", models.ToolTypeClient).First(&tool).Error)

	return &chatOwnerFixture{
		toolID: tool.ID,
		a:      a, owner: owner, other: other, outsider: outsider, chat: chat,
		router: func(u *models.User) *gin.Engine {
			r := gin.New()
			authed := r.Group("/common")
			authed.Use(func(c *gin.Context) { c.Set("user", u); c.Next() })
			a.SetupChatRoutes(authed)
			return r
		},
	}
}

func (f *chatOwnerFixture) newSession(t *gotest.T) string {
	t.Helper()
	w := apitest.PerformRequest(f.router(f.owner), "POST", fmt.Sprintf("/common/chat/%d/sessions", f.chat.ID), map[string]any{})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var sess V2SessionResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &sess))
	require.NotEmpty(t, sess.SessionID)
	return sess.SessionID
}

// C-M2: a chat the user is not given is not found, on both chat APIs.
func TestChatSessionStart_RequiresChatEntitlement(t *gotest.T) {
	f := newChatOwnerFixture(t)
	outsider := f.router(f.outsider)

	w := apitest.PerformRequest(outsider, "GET", fmt.Sprintf("/common/chat/%d", f.chat.ID), nil)
	assert.Equal(t, http.StatusNotFound, w.Code, "v1 SSE: %s", w.Body.String())
	w = apitest.PerformRequest(outsider, "POST", fmt.Sprintf("/common/chat/%d/sessions", f.chat.ID), map[string]any{})
	assert.Equal(t, http.StatusNotFound, w.Code, "v2 create: %s", w.Body.String())

	// The entitled user still starts sessions.
	f.newSession(t)
}

// CanAccessChat gives the chats Enterprise's GetUserEntitlements gives: an
// admin any chat, a member the chats of their live groups, nobody a chat that
// does not exist or a deleted group's chat.
func TestCanAccessChat_MatchesEntitlements(t *gotest.T) {
	f := newChatOwnerFixture(t)
	svc := f.a.service
	can := func(u *models.User, chatID uint) bool {
		t.Helper()
		ok, err := svc.CanAccessChat(u.ID, chatID)
		require.NoError(t, err)
		return ok
	}
	assert.True(t, can(f.owner, f.chat.ID))
	assert.False(t, can(f.outsider, f.chat.ID))
	assert.False(t, can(f.owner, f.chat.ID+1000))

	admin := &models.User{Email: "admin@test.com", Name: "Admin", EmailVerified: true, IsAdmin: true}
	require.NoError(t, admin.Create(svc.DB))
	assert.True(t, can(admin, f.chat.ID))

	require.NoError(t, svc.DB.Delete(&models.Group{}, f.chat.Groups[0].ID).Error)
	assert.False(t, can(f.owner, f.chat.ID))
}

// C-M3: another user's session ID gets nothing on any chat route, whether the
// session is live in the hub or dormant in the database.
func TestChatSessionRoutes_RefuseAnotherUsersSession(t *gotest.T) {
	f := newChatOwnerFixture(t)
	sessionID := f.newSession(t)
	other := f.router(f.other)

	routes := []struct {
		method, path string
		body         any
	}{
		{"GET", fmt.Sprintf("/common/chat/%d?session_id=%s", f.chat.ID, sessionID), nil},
		{"POST", fmt.Sprintf("/common/chat/%d/messages?session_id=%s", f.chat.ID, sessionID), map[string]any{"type": "user_message", "payload": "hi"}},
		{"POST", fmt.Sprintf("/common/chat-sessions/%s/datasources", sessionID), map[string]any{"datasource_id": 1}},
		{"DELETE", fmt.Sprintf("/common/chat-sessions/%s/datasources/1", sessionID), nil},
		{"POST", fmt.Sprintf("/common/chat-sessions/%s/tools", sessionID), map[string]any{"tool_id": fmt.Sprint(f.toolID)}},
		{"DELETE", fmt.Sprintf("/common/chat-sessions/%s/tools/1", sessionID), nil},
		{"POST", fmt.Sprintf("/common/chat-sessions/%s/upload", sessionID), nil},
		{"PUT", fmt.Sprintf("/common/chat-sessions/%s/messages/1", sessionID), map[string]any{"new_content": "x"}},
		{"PUT", fmt.Sprintf("/common/chat-sessions/%s/messages/1", sessionID), map[string]any{"new_content": "x", "index": 0}},
		{"POST", fmt.Sprintf("/common/chat/%d/sessions", f.chat.ID), map[string]any{"session_id": sessionID}},
		{"POST", fmt.Sprintf("/common/chat-sessions/%s/runs", sessionID), map[string]any{"message": "hi"}},
		{"POST", fmt.Sprintf("/common/chat-sessions/%s/cancel", sessionID), nil},
		{"GET", fmt.Sprintf("/common/chat-sessions/%s/messages/v2", sessionID), nil},
	}
	check := func(state string) {
		for _, r := range routes {
			w := apitest.PerformRequest(other, r.method, r.path, r.body)
			assert.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, w.Code,
				"%s: %s %s -> %d %s", state, r.method, r.path, w.Code, w.Body.String())
		}
	}
	check("live")

	// The owner's own session keeps working.
	w := apitest.PerformRequest(f.router(f.owner), "DELETE", fmt.Sprintf("/common/chat-sessions/%s/tools/999", sessionID), nil)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())

	getChatHub().Remove(sessionID)
	check("dormant")

	// Loading a dormant session for another user neither loads it nor
	// creates a history record for an unknown ID.
	var n int64
	require.NoError(t, f.a.service.DB.Model(&models.ChatHistoryRecord{}).Where("session_id = ?", "no-such-session").Count(&n).Error)
	w = apitest.PerformRequest(other, "DELETE", "/common/chat-sessions/no-such-session/tools/1", nil)
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	require.NoError(t, f.a.service.DB.Model(&models.ChatHistoryRecord{}).Where("session_id = ?", "no-such-session").Count(&n).Error)
	assert.Zero(t, n, "no record is created for an unknown session ID")

	// And the owner still resumes it.
	w = apitest.PerformRequest(f.router(f.owner), "DELETE", fmt.Sprintf("/common/chat-sessions/%s/tools/999", sessionID), nil)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// v2 assertSessionOwner used to let anyone through when the session had no
// history record: a live session is now checked against its own user.
func TestChatV2_LiveSessionWithoutRecordRefusesOtherUser(t *gotest.T) {
	f := newChatOwnerFixture(t)
	sessionID := f.newSession(t)
	require.NoError(t, f.a.service.DB.Unscoped().Where("session_id = ?", sessionID).Delete(&models.ChatHistoryRecord{}).Error)

	other := f.router(f.other)
	w := apitest.PerformRequest(other, "POST", fmt.Sprintf("/common/chat-sessions/%s/cancel", sessionID), nil)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	w = apitest.PerformRequest(other, "POST", fmt.Sprintf("/common/chat-sessions/%s/runs", sessionID), map[string]any{"message": "hi"})
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	w = apitest.PerformRequest(other, "POST", fmt.Sprintf("/common/chat/%d/sessions", f.chat.ID), map[string]any{"session_id": sessionID})
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())

	w = apitest.PerformRequest(f.router(f.owner), "POST", fmt.Sprintf("/common/chat-sessions/%s/cancel", sessionID), nil)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}
