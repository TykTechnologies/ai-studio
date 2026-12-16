package services

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// failDatasourceWrites makes every write of a datasource row fail, as a
// database error after the API's checks would.
func failDatasourceWrites(t *testing.T, db *gorm.DB) {
	t.Helper()
	boom := func(tx *gorm.DB) {
		if tx.Statement.Table == "datasources" {
			_ = tx.AddError(errors.New("injected write failure"))
		}
	}
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:fail_datasources_create", boom))
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:fail_datasources_update", boom))
	t.Cleanup(func() {
		_ = db.Callback().Create().Remove("test:fail_datasources_create")
		_ = db.Callback().Update().Remove("test:fail_datasources_update")
	})
}

// TAS-123: a datasource's identity requirements are stored in the same
// write as the row. A failed update leaves the stored ones (and the
// namespace the edge check looked at) as they were, and a failed create
// leaves no datasource behind.
func TestDatasourceIdentityRequirementsSavedWithTheRow(t *testing.T) {
	db := setupTestDB(t)
	s := NewService(db)
	delegated := &models.IdentityRequirements{MinAssurance: "delegated", RequiredACR: " mfa  phr "}

	ds, err := s.CreateDatasourceWithRef(db, models.ExternalRef{}, delegated, "Docs", "s", "l", "", "", 2, 1, nil,
		"", "pgvector", "", "db", EmbedderInput{}, true, "us")
	require.NoError(t, err)
	assert.Equal(t, "mfa phr", ds.IdentityRequirements.RequiredACR, "normalized")
	stored := func() *models.Datasource {
		got, err := s.GetDatasourceByID(ds.ID)
		require.NoError(t, err)
		return got
	}
	assert.Equal(t, models.IdentityRequirements{MinAssurance: "delegated", RequiredACR: "mfa phr"}, stored().IdentityRequirements)

	t.Run("a failed update leaves them as stored", func(t *testing.T) {
		failDatasourceWrites(t, db)
		_, err := s.UpdateDatasourceWithRef(models.ExternalRef{}, &models.IdentityRequirements{}, ds.ID, "Docs", "s", "l", "", "", 2,
			"", "pgvector", "", "db", EmbedderInput{}, true, nil, 1, "eu")
		require.Error(t, err)
		got := stored()
		assert.Equal(t, "delegated", got.IdentityRequirements.MinAssurance, "not cleared")
		assert.Equal(t, "us", got.Namespace, "not moved")
	})

	t.Run("a failed create leaves nothing", func(t *testing.T) {
		failDatasourceWrites(t, db)
		_, err := s.CreateDatasourceWithRef(db, models.ExternalRef{}, delegated, "Other", "s", "l", "", "", 2, 1, nil,
			"", "pgvector", "", "db", EmbedderInput{}, true, "us")
		require.Error(t, err)
		var n int64
		require.NoError(t, db.Model(&models.Datasource{}).Where("name = ?", "Other").Count(&n).Error)
		assert.Zero(t, n)
	})

	t.Run("bad requirements are refused before anything is written", func(t *testing.T) {
		_, err := s.UpdateDatasourceWithRef(models.ExternalRef{}, &models.IdentityRequirements{MinAssurance: "bogus"}, ds.ID, "Renamed", "s", "l", "", "", 2,
			"", "pgvector", "", "db", EmbedderInput{}, true, nil, 1, "us")
		require.Error(t, err)
		assert.Equal(t, "Docs", stored().Name)
	})

	t.Run("nil keeps them; a value replaces them in the same save", func(t *testing.T) {
		_, err := s.UpdateDatasourceWithRef(models.ExternalRef{}, nil, ds.ID, "Docs", "edited", "l", "", "", 2,
			"", "pgvector", "", "db", EmbedderInput{}, true, nil, 1, "us")
		require.NoError(t, err)
		assert.Equal(t, "delegated", stored().IdentityRequirements.MinAssurance)
		_, err = s.UpdateDatasourceWithRef(models.ExternalRef{}, &models.IdentityRequirements{}, ds.ID, "Docs", "edited", "l", "", "", 2,
			"", "pgvector", "", "db", EmbedderInput{}, true, nil, 1, "us")
		require.NoError(t, err)
		assert.True(t, stored().IdentityRequirements.IsZeroIdentityRequirements())
	})
}
