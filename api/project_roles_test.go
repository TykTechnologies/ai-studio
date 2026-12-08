package api

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/stretchr/testify/assert"
)

// The authz project role names are the stored project_roles values.
func TestProjectRoleNamesMatchModels(t *testing.T) {
	assert.Equal(t, models.ProjectRoleLead, authz.ProjectLead)
	assert.Equal(t, models.ProjectRoleCoordinator, authz.ProjectCoordinator)
}

func TestLeadMayPatch(t *testing.T) {
	alloc := 10.0
	name := "x"
	var only ProjectAttributes
	only.DefaultMemberAllocation = &alloc
	assert.True(t, leadMayPatch(&only))
	var clear ProjectAttributes
	clear.ClearDefaultMemberAllocation = true
	assert.True(t, leadMayPatch(&clear))
	more := only
	more.Name = &name
	assert.False(t, leadMayPatch(&more))
	var ext ProjectAttributes
	ext.DefaultMemberAllocation = &alloc
	ext.ExternalID = "team/x"
	assert.False(t, leadMayPatch(&ext))
}
