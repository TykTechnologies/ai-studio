package models_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
)

// TAS-123 (znqr.163): an LLM or datasource is never stored with identity
// requirements the gateway cannot read, whatever writes it: the save hooks
// refuse bad values.
func TestIdentityRequirementsValidatedOnSave(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	bad := models.IdentityRequirements{MinAssurance: "high"}
	good := models.IdentityRequirements{MinAssurance: "jwt", MaxDelegationDepth: 1}

	err := db.Create(&models.LLM{Name: "bad", Vendor: models.OPENAI, IdentityRequirements: bad}).Error
	assert.ErrorIs(t, err, models.ErrInvalidIdentityRequirements)
	err = db.Create(&models.Datasource{Name: "bad", IdentityRequirements: bad}).Error
	assert.ErrorIs(t, err, models.ErrInvalidIdentityRequirements)

	llm := &models.LLM{Name: "good", Vendor: models.OPENAI, IdentityRequirements: good}
	require.NoError(t, db.Create(llm).Error)
	ds := &models.Datasource{Name: "good", IdentityRequirements: good}
	require.NoError(t, db.Create(ds).Error)

	llm.IdentityRequirements.MaxDelegationDepth = -1
	assert.ErrorIs(t, db.Save(llm).Error, models.ErrInvalidIdentityRequirements, "an update too")
	ds.IdentityRequirements.RequireSubject = "sometimes"
	assert.ErrorIs(t, db.Save(ds).Error, models.ErrInvalidIdentityRequirements, "an update too")
}
