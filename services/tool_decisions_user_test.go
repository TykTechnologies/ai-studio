package services

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// The decisions of a deleted user stay until their retention ends: they hold
// the user's ID only.
func TestDeleteUser_KeepsToolDecisions(t *testing.T) {
	db := setupTestDB(t)
	s := NewService(db)
	u := &models.User{Email: "dev@example.com", Name: "Dev", EmailVerified: true}
	require.NoError(t, u.Create(db))
	now := time.Now().UTC()
	saved, err := models.SaveToolDecisions(db, []*models.ToolDecision{{DecisionID: "0123456789abcdef", DecidedAt: now, UserID: u.ID, AppID: 1,
		AgentType: models.AgentTypeCodex, ToolKind: "shell", Outcome: "deny"}}, now)
	require.NoError(t, err)
	require.Equal(t, 1, saved.Stored)
	require.NoError(t, s.DeleteUser(u))
	var left []models.ToolDecision
	require.NoError(t, db.Find(&left).Error)
	require.Len(t, left, 1)
	assert.Equal(t, u.ID, left[0].UserID)
}
