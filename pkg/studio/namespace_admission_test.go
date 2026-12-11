package studio

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/TykTechnologies/midsommar/v2/services/pushes"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A newly licensed namespace gets a configuration push, recorded for its
// edges and stamped as the namespace's last push (the pending-changes
// baseline); a namespace with no edge to push to is not an error.
func TestPushAdmittedNamespaces(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/p.db"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&models.EdgeInstance{}, &models.ClusterNode{}, &models.PushOperation{}, &models.EdgePushCommand{}, &models.NamespaceSyncStatus{}))
	now := time.Now()
	require.NoError(t, db.Create(&models.EdgeInstance{EdgeID: "edge-a", Namespace: "team-a", Status: models.EdgeStatusConnected, LastHeartbeat: &now}).Error)

	c := pushes.New(db, "node-a", nil, pushes.Options{Entitlements: entitlements.NewCommunityService()})
	before := time.Now()
	pushAdmittedNamespaces(db, c)([]string{"team-a", "team-empty"})

	var ops []models.PushOperation
	require.NoError(t, db.Find(&ops).Error)
	require.Len(t, ops, 1)
	assert.Equal(t, pushes.ScopeNamespace, ops[0].Scope)
	assert.Equal(t, "team-a", ops[0].Namespace)
	assert.Equal(t, admissionInitiator, ops[0].InitiatedBy)
	var cmds []models.EdgePushCommand
	require.NoError(t, db.Where("operation_id = ?", ops[0].OperationID).Find(&cmds).Error)
	require.Len(t, cmds, 1)
	assert.Equal(t, "edge-a", cmds[0].EdgeID)

	var status models.NamespaceSyncStatus
	require.NoError(t, status.GetByNamespace(db, "team-a"))
	require.NotNil(t, status.LastPushAt)
	assert.False(t, status.LastPushAt.Before(before.Add(-time.Second)))
	var empty int64
	require.NoError(t, db.Model(&models.NamespaceSyncStatus{}).Where("namespace = ?", "team-empty").Count(&empty).Error)
	assert.Zero(t, empty, "no push, no stamp")
}
