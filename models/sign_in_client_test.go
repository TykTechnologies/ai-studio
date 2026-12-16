package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func initModelsDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, InitModels(db))
	return db
}

func TestAgentTypeSlugs(t *testing.T) {
	for _, agentType := range SignInAgentTypes {
		got, ok := AgentTypeFromSlug(AgentTypeSlug(agentType))
		require.True(t, ok, agentType)
		assert.Equal(t, agentType, got)
	}
	assert.Equal(t, "claude-code", AgentTypeSlug(AgentTypeClaudeCode))
	for _, bad := range []string{"claude_code", "", "nope", "claude-code-x", "Claude-Code"} {
		_, ok := AgentTypeFromSlug(bad)
		assert.False(t, ok, bad)
	}
}

// Upgrading a database written before self_registered: a client without
// an owner is marked self-registered once, one with an owner is not, and
// the seeded sign-in clients are not.
func TestBackfillSelfRegisteredOnUpgrade(t *testing.T) {
	db := initModelsDB(t)
	require.NoError(t, db.Exec("DELETE FROM o_auth_clients").Error)
	require.NoError(t, db.Migrator().DropColumn(&OAuthClient{}, "self_registered"))
	user := User{Email: "owner@example.com", Name: "Owner"}
	require.NoError(t, db.Create(&user).Error)
	insert := "INSERT INTO o_auth_clients (created_at, updated_at, client_id, client_secret, client_name, redirect_uris, user_id) VALUES (CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, ?, '', ?, 'https://x.example/cb', ?)"
	require.NoError(t, db.Exec(insert, "ownerless", "Ownerless", nil).Error)
	require.NoError(t, db.Exec(insert, "owned", "Owned", user.ID).Error)

	require.NoError(t, InitModels(db))
	get := func(clientID string) OAuthClient {
		var c OAuthClient
		require.NoError(t, db.Where("client_id = ?", clientID).First(&c).Error)
		return c
	}
	assert.True(t, get("ownerless").SelfRegistered)
	assert.False(t, get("owned").SelfRegistered)
	assert.False(t, get("claude-code").SelfRegistered, "seeded after the backfill")
	assert.Nil(t, get("claude-code").UserID)

	// Once only: a later start does not mark an ownerless client again.
	require.NoError(t, db.Model(&OAuthClient{}).Where("client_id = ?", "ownerless").Update("self_registered", false).Error)
	require.NoError(t, InitModels(db))
	assert.False(t, get("ownerless").SelfRegistered)
}

func TestSignInClientPerAgentType(t *testing.T) {
	db := initModelsDB(t)
	dup := NewSignInClient(AgentTypeCodex)
	dup.ClientID = "another"
	assert.Error(t, db.Create(dup).Error, "one sign-in client per agent type")
	var n int64
	require.NoError(t, db.Model(&OAuthClient{}).Where("agent_type = ''").Count(&n).Error)
	assert.Zero(t, n)
}

func TestResolveAgentPolicy(t *testing.T) {
	db := initModelsDB(t)
	p1, p2 := uint(1), uint(2)
	_, err := ResolveAgentPolicy(db, AgentTypeCodex, &p1)
	assert.ErrorIs(t, err, ErrAgentPolicyAssignmentNotFound)

	require.NoError(t, db.Create(&AgentPolicyAssignment{AgentType: AgentTypeCodex, PackID: "base", PackVersion: "1"}).Error)
	require.NoError(t, db.Create(&AgentPolicyAssignment{AgentType: AgentTypeCodex, ProjectID: &p1, PackID: "p1", PackVersion: "2"}).Error)
	assert.Error(t, db.Create(&AgentPolicyAssignment{AgentType: AgentTypeCodex, PackID: "again", PackVersion: "1"}).Error, "one Studio-wide assignment")
	assert.Error(t, db.Create(&AgentPolicyAssignment{AgentType: AgentTypeCodex, ProjectID: &p1, PackID: "again", PackVersion: "1"}).Error, "one per project")

	a, err := ResolveAgentPolicy(db, AgentTypeCodex, &p1)
	require.NoError(t, err)
	assert.Equal(t, "p1", a.PackID)
	a, err = ResolveAgentPolicy(db, AgentTypeCodex, &p2)
	require.NoError(t, err)
	assert.Equal(t, "base", a.PackID, "no override: the Studio-wide one")
	a, err = ResolveAgentPolicy(db, AgentTypeCodex, nil)
	require.NoError(t, err)
	assert.Equal(t, "base", a.PackID)
	_, err = ResolveAgentPolicy(db, AgentTypeClaudeCode, &p1)
	assert.ErrorIs(t, err, ErrAgentPolicyAssignmentNotFound)
}

func TestDefaultSignInProject(t *testing.T) {
	one := []SignInProject{{ID: 4}}
	two := []SignInProject{{ID: 4}, {ID: 7}}
	seven, nine := uint(7), uint(9)

	got, err := DefaultSignInProject(&OAuthClient{}, nil)
	assert.NoError(t, err)
	assert.Nil(t, got, "no project")
	got, err = DefaultSignInProject(&OAuthClient{}, one)
	require.NoError(t, err)
	assert.Equal(t, uint(4), *got, "the only project")
	_, err = DefaultSignInProject(&OAuthClient{}, two)
	assert.ErrorIs(t, err, ErrSignInProjectRequired)
	got, err = DefaultSignInProject(&OAuthClient{DefaultProjectID: &seven}, two)
	require.NoError(t, err)
	assert.Equal(t, uint(7), *got, "the agent type's default")
	got, err = DefaultSignInProject(&OAuthClient{DefaultProjectID: &nine}, one)
	require.NoError(t, err)
	assert.Equal(t, uint(4), *got, "not a member of the default: the only project")
	_, err = DefaultSignInProject(&OAuthClient{DefaultProjectID: &nine}, two)
	assert.ErrorIs(t, err, ErrSignInProjectRequired)
}
