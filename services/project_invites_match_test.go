package services_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// matchSpy records MatchEmailInvites calls in place of the Enterprise
// projects service (which does the matching; see its invites tests).
type matchSpy struct {
	projects.Service
	mu    sync.Mutex
	users []uint
	err   error
}

func (m *matchSpy) MatchEmailInvites(_ context.Context, u *models.User) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.users = append(m.users, u.ID)
	return m.err
}

func (m *matchSpy) calls() []uint {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]uint(nil), m.users...)
}

func TestMatchProjectInvites_GuardsAndErrors(t *testing.T) {
	svc := newHostIdentityService(t)
	spy := &matchSpy{}
	svc.Projects = spy

	svc.MatchProjectInvites(nil)
	svc.MatchProjectInvites(&models.User{})
	assert.Empty(t, spy.calls(), "no user, or one not saved yet: nothing to match")

	svc.MatchProjectInvites(&models.User{ID: 5})
	assert.Equal(t, []uint{5}, spy.calls())

	// A failure is logged, never returned or panicked on.
	spy.err = errors.New("db down")
	assert.NotPanics(t, func() { svc.MatchProjectInvites(&models.User{ID: 6}) })
	assert.Equal(t, []uint{5, 6}, spy.calls())
}

func TestCreateUser_MatchesProjectInvites(t *testing.T) {
	svc := newHostIdentityService(t)
	spy := &matchSpy{}
	svc.Projects = spy

	user, err := svc.CreateUser(services.UserDTO{Email: "new@example.test", Name: "New", Password: "password123"})
	require.NoError(t, err)
	assert.Equal(t, []uint{user.ID}, spy.calls(), "a new account picks up invites sent to its address")
}

func TestProvisionHostUser_MatchesProjectInvitesWhenStampingLogin(t *testing.T) {
	svc := newHostIdentityService(t)
	spy := &matchSpy{}
	svc.Projects = spy

	user, err := svc.ProvisionHostUser(services.HostIdentity{Subject: "u-1", Email: "ada@example.com", Name: "Ada"})
	require.NoError(t, err)
	first := spy.calls()
	require.NotEmpty(t, first, "first sight matches")
	for _, id := range first {
		assert.Equal(t, user.ID, id)
	}

	// A repeat within the login-stamp interval does not match again.
	_, err = svc.ProvisionHostUser(services.HostIdentity{Subject: "u-1", Email: "ada@example.com", Name: "Ada"})
	require.NoError(t, err)
	assert.Equal(t, first, spy.calls())
}
