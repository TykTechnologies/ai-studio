package analytics

import (
	"context"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A member App's edge traffic (a token-auth client on a Microgateway) is
// charged to its project: the stored record and proxy log carry the
// project, and the record its budget code.
func TestRecordEdgeBatch_MemberAppChargesTheProject(t *testing.T) {
	db := edgeBatchSQLite(t)
	require.NoError(t, db.AutoMigrate(&models.User{}, &models.App{}, &models.Project{}))
	h := edgeBatchHandler(t, db)
	p := &models.Project{Name: "Apollo", BudgetCode: "APL-1001"}
	require.NoError(t, db.Create(p).Error)
	user := &models.User{Email: "member@example.test"}
	require.NoError(t, db.Create(user).Error)
	app := &models.App{Name: "member", UserID: user.ID, ProjectID: &p.ID, ManagedByProject: true}
	require.NoError(t, db.Create(app).Error)

	b := testEdgeBatch("k1")
	for _, l := range b.ProxyLogs {
		l.AppID = app.ID
	}
	b.ChatRecords[0].AppID = app.ID
	stored, err := h.RecordEdgeBatch(context.Background(), b)
	require.NoError(t, err)
	require.True(t, stored)

	var rec models.LLMChatRecord
	require.NoError(t, db.First(&rec).Error)
	require.NotNil(t, rec.ProjectID)
	assert.Equal(t, p.ID, *rec.ProjectID)
	assert.Equal(t, "APL-1001", rec.BudgetCode)
	var logs []models.ProxyLog
	require.NoError(t, db.Find(&logs).Error)
	require.Len(t, logs, 2)
	for _, l := range logs {
		require.NotNil(t, l.ProjectID)
		assert.Equal(t, p.ID, *l.ProjectID)
	}
}
