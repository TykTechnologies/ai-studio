package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	gotest "testing"

	"github.com/TykTechnologies/midsommar/v2/api"
	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// onProjects is a projects service with the Enterprise feature on; the chat
// project checks read memberships from the database themselves.
type onProjects struct{ projects.Service }

func (onProjects) Enabled() bool { return true }

// A v2 session created with project_id is charged to it (201), and resuming
// it with another of the user's projects moves the charge (200).
func TestChatV2_SessionProject(t *gotest.T) {
	os.Setenv("ENVIRONMENT", "test")
	os.Setenv("ENABLE_ANALYTICS", "false")
	defer os.Unsetenv("ENVIRONMENT")
	defer os.Unsetenv("ENABLE_ANALYTICS")
	gin.SetMode(gin.TestMode)

	db := apitest.SetupTestDB(t)
	service := apitest.SetupTestService(db)
	service.Projects = onProjects{}
	config := apitest.SetupTestAuthConfig(db, service)
	authService := apitest.SetupTestAuthService(db, service)
	a := api.NewAPI(service, true, authService, config, nil, apitest.EmptyFile, nil)

	user := &models.User{Email: "v2proj@test.com", Name: "V2 Project", IsAdmin: true, EmailVerified: true, ShowChat: true}
	require.NoError(t, user.Create(db))
	group := &models.Group{Name: "Default"}
	require.NoError(t, group.Create(db))
	require.NoError(t, service.AddUserToGroup(user.ID, group.ID))
	chat := &models.Chat{
		LLM:         &models.LLM{Name: "Dummy LLM", Vendor: models.MOCK_VENDOR, Active: true},
		LLMSettings: &models.LLMSettings{ModelName: "dummy"},
		Name:        "V2 Project Chat",
		Groups:      []models.Group{*group},
	}
	require.NoError(t, chat.Create(db))
	var ids []uint
	for _, code := range []string{"V2P-1", "V2P-2"} {
		p := models.Project{Name: code, BudgetCode: code, Status: models.ProjectStatusActive}
		require.NoError(t, db.Create(&p).Error)
		require.NoError(t, db.Create(&models.ProjectMember{ProjectID: p.ID, UserID: user.ID, Status: models.ProjectMemberActive}).Error)
		ids = append(ids, p.ID)
	}

	router := gin.New()
	authed := router.Group("/common")
	authed.Use(func(c *gin.Context) { c.Set("user", user); c.Next() })
	a.SetupChatRoutes(authed)
	stored := func(sessionID string) *uint {
		var r models.ChatHistoryRecord
		require.NoError(t, db.Where("session_id = ?", sessionID).First(&r).Error)
		return r.ProjectID
	}
	path := fmt.Sprintf("/common/chat/%d/sessions", chat.ID)

	w := apitest.PerformRequest(router, "POST", path, map[string]any{"project_id": ids[0]})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var sess api.V2SessionResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &sess))
	require.NotNil(t, stored(sess.SessionID))
	assert.Equal(t, ids[0], *stored(sess.SessionID))

	w = apitest.PerformRequest(router, "POST", path, map[string]any{"session_id": sess.SessionID, "project_id": ids[1]})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, ids[1], *stored(sess.SessionID))

	// Resuming without project_id leaves the session's project.
	w = apitest.PerformRequest(router, "POST", path, map[string]any{"session_id": sess.SessionID})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, ids[1], *stored(sess.SessionID))
}
