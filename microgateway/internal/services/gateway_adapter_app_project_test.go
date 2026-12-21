package services

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// GetAppProject reads what the custom endpoints' project rules need (the
// App's id, project and member flag) in one narrow SELECT, not the App
// with its associations (znqr.15 Visor C2). An ordinary App has no
// project; an unknown or deleted App is not found.
func TestGatewayServiceAdapter_GetAppProject(t *testing.T) {
	db := setupTestDB(t)
	member := &database.App{Name: "member", IsActive: true, ProjectID: 61, ProjectCode: "OLD", ProjectArchived: true, ManagedByProject: true}
	plain := &database.App{Name: "plain", IsActive: true}
	gone := &database.App{Name: "gone", IsActive: true, ProjectID: 61}
	for _, a := range []*database.App{member, plain, gone} {
		require.NoError(t, db.Create(a).Error)
	}
	require.NoError(t, db.Delete(gone).Error)
	llm := &database.LLM{Name: "l", Slug: "l", Vendor: "openai", IsActive: true}
	require.NoError(t, db.Create(llm).Error)
	require.NoError(t, db.Model(member).Association("LLMs").Append(llm))

	var queries atomic.Int32
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:count_app_project_queries", func(*gorm.DB) { queries.Add(1) }))
	a := &GatewayServiceAdapter{db: db}

	app, err := a.GetAppProject(context.Background(), member.ID)
	require.NoError(t, err)
	assert.Equal(t, member.ID, app.ID)
	require.NotNil(t, app.ProjectID)
	assert.EqualValues(t, 61, *app.ProjectID)
	assert.True(t, app.ManagedByProject)
	assert.Empty(t, app.LLMs, "no associations are loaded")
	assert.EqualValues(t, 1, queries.Load(), "one SELECT")

	app, err = a.GetAppProject(context.Background(), plain.ID)
	require.NoError(t, err)
	assert.Nil(t, app.ProjectID)
	assert.False(t, app.ManagedByProject)

	_, err = a.GetAppProject(context.Background(), gone.ID)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	_, err = a.GetAppProject(context.Background(), 9999)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
}
