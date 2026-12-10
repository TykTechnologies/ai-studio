package authz

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestProjectRoleSatisfies(t *testing.T) {
	assert.True(t, ProjectRoleSatisfies(ProjectLead, ProjectLead))
	assert.True(t, ProjectRoleSatisfies(ProjectLead, ProjectCoordinator), "a Lead covers a Coordinator action")
	assert.True(t, ProjectRoleSatisfies(ProjectCoordinator, ProjectCoordinator))
	assert.False(t, ProjectRoleSatisfies(ProjectCoordinator, ProjectLead))
	assert.False(t, ProjectRoleSatisfies("", ProjectCoordinator))
	assert.False(t, ProjectRoleSatisfies("owner", ""), "an unknown role covers nothing")
}

func TestContextProjectRoles(t *testing.T) {
	calls := 0
	x := NewContext(1, false, nil).WithProjectRoles(func() (map[uint]string, error) {
		calls++
		return map[uint]string{7: ProjectLead, 9: ProjectCoordinator}, nil
	})
	assert.Zero(t, calls, "resolved lazily")
	assert.Equal(t, ProjectLead, x.ProjectRole(7))
	assert.Equal(t, "", x.ProjectRole(8))
	assert.True(t, x.HoldsProjectRole(ProjectLead))
	assert.True(t, x.HoldsProjectRole(ProjectCoordinator))
	assert.Equal(t, 1, calls, "resolved once per request")

	coordOnly := NewContext(1, false, nil).WithProjectRoles(func() (map[uint]string, error) {
		return map[uint]string{9: ProjectCoordinator}, nil
	})
	assert.False(t, coordOnly.HoldsProjectRole(ProjectLead))

	failing := NewContext(1, false, nil).WithProjectRoles(func() (map[uint]string, error) {
		return map[uint]string{7: ProjectLead}, errors.New("db down")
	})
	assert.Equal(t, "", failing.ProjectRole(7), "fails closed")
	assert.False(t, failing.HoldsProjectRole(ProjectCoordinator))

	none := NewContext(1, false, nil)
	assert.False(t, none.HoldsProjectRole(ProjectCoordinator))
}
