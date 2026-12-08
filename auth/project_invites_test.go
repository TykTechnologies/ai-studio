package auth_test

import (
	"context"
	"net/http"
	"net/http/httptest"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sessionMatchSpy records MatchEmailInvites in place of the Enterprise
// projects service.
type sessionMatchSpy struct {
	projects.Service
	users []uint
}

func (m *sessionMatchSpy) MatchEmailInvites(_ context.Context, u *models.User) error {
	m.users = append(m.users, u.ID)
	return nil
}

// Every sign-in (password, SSO, magic link) ends in SetUserSession, which
// attaches project invites sent to the user's email address.
func (suite *AuthServiceTestSuite) TestSetUserSession_MatchesProjectInvites() {
	t := suite.T()
	spy := &sessionMatchSpy{}
	suite.service.Projects = spy

	user := &models.User{Email: "invited@example.com", Password: "password"}
	require.NoError(t, suite.db.Create(user).Error)

	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request, _ = http.NewRequest("GET", "/", nil)
	require.NoError(t, suite.authService.SetUserSession(c, user))
	assert.Equal(t, []uint{user.ID}, spy.users)
}
