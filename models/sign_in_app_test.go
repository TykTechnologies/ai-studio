package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TAS-84 znqr.171: what a sign-in token's binding lets it use.
func TestSignInAppRefusal(t *testing.T) {
	const user = uint(7)
	p, q := uint(3), uint(4)
	member := func(project uint) *App {
		return &App{UserID: user, ManagedByProject: true, ProjectID: &project, Kind: AppKindProjectMember}
	}
	standalone := &App{UserID: user}
	pinned := &App{UserID: user, ProjectID: &p} // charged to the project, not its member App
	othersMember := &App{UserID: 8, ManagedByProject: true, ProjectID: &p, Kind: AppKindProjectMember}
	// An agent's member App in the same project: its project owns it.
	agentMember := &App{UserID: user, ManagedByProject: true, ProjectID: &p, Kind: AppKindAgent, OwnerType: AppOwnerProject}
	// The kind alone refuses an agent App, whoever owns it.
	userAgent := &App{UserID: user, ManagedByProject: true, ProjectID: &p, Kind: AppKindAgent}
	signIn := func(project *uint) *AccessToken {
		return &AccessToken{UserID: user, SignInBinding: SignInBinding{AgentType: AgentTypeClaudeCode, ProjectID: project}}
	}

	assert.Empty(t, SignInAppRefusal(signIn(&p), member(p)), "its project's member App")
	assert.NotEmpty(t, SignInAppRefusal(signIn(&p), member(q)), "another project's member App")
	assert.NotEmpty(t, SignInAppRefusal(signIn(&p), standalone), "a standalone App")
	assert.NotEmpty(t, SignInAppRefusal(signIn(&p), pinned), "an App only charged to the project")
	assert.NotEmpty(t, SignInAppRefusal(signIn(&p), othersMember), "another user's member App in the project")
	assert.NotEmpty(t, SignInAppRefusal(signIn(&p), agentMember), "an agent's member App in the project")
	assert.NotEmpty(t, SignInAppRefusal(signIn(&p), userAgent), "an agent App in the project")
	assert.NotEmpty(t, SignInAppRefusal(signIn(nil), member(p)), "no project: a member App")
	assert.Empty(t, SignInAppRefusal(signIn(nil), standalone), "no project: a standalone App")
	assert.NotEmpty(t, SignInAppRefusal(signIn(nil), &App{UserID: 8}), "no project: another user's standalone App")
	// zcgh: a standalone agent App its user owns.
	assert.NotEmpty(t, SignInAppRefusal(signIn(nil), &App{UserID: user, Kind: AppKindAgent, OwnerType: AppOwnerUser}), "no project: the user's own agent App")
	assert.NotEmpty(t, SignInAppRefusal(signIn(&p), nil), "no App")
	assert.NotEmpty(t, SignInAppRefusal(signIn(nil), nil), "no project, no App")
	assert.Empty(t, SignInAppRefusal(&AccessToken{}, member(p)), "not a sign-in token: not this check's")
	assert.Empty(t, SignInAppRefusal(nil, member(p)), "no token: not this check's")
}
