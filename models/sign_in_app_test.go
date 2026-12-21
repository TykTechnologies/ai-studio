package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TAS-84 znqr.171: what a sign-in token's binding lets it use.
func TestSignInAppRefusal(t *testing.T) {
	p, q := uint(3), uint(4)
	member := func(project uint) *App {
		return &App{ManagedByProject: true, ProjectID: &project, Kind: AppKindProjectMember}
	}
	standalone := &App{}
	pinned := &App{ProjectID: &p} // charged to the project, not its member App
	signIn := func(project *uint) *AccessToken {
		return &AccessToken{SignInBinding: SignInBinding{AgentType: AgentTypeClaudeCode, ProjectID: project}}
	}

	assert.Empty(t, SignInAppRefusal(signIn(&p), member(p)), "its project's member App")
	assert.NotEmpty(t, SignInAppRefusal(signIn(&p), member(q)), "another project's member App")
	assert.NotEmpty(t, SignInAppRefusal(signIn(&p), standalone), "a standalone App")
	assert.NotEmpty(t, SignInAppRefusal(signIn(&p), pinned), "an App only charged to the project")
	assert.NotEmpty(t, SignInAppRefusal(signIn(nil), member(p)), "no project: a member App")
	assert.Empty(t, SignInAppRefusal(signIn(nil), standalone), "no project: a standalone App")
	assert.Empty(t, SignInAppRefusal(&AccessToken{}, member(p)), "not a sign-in token: not this check's")
}
