package models

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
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
	// The sign-in clients, which only the Enterprise Edition seeds.
	require.NoError(t, EnsureSignInClients(db))
	return db
}

func TestSignInClientsSeededInEnterpriseOnly(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, InitModels(db))
	var n int64
	require.NoError(t, db.Model(&OAuthClient{}).Where("agent_type <> ''").Count(&n).Error)
	if config.IsEnterprise() {
		assert.EqualValues(t, len(SignInAgentTypes), n)
	} else {
		assert.Zero(t, n, "Community Edition seeds no sign-in clients")
	}
}

func TestAgentTypeSlugs(t *testing.T) {
	for _, agentType := range SignInAgentTypes {
		got, ok := AgentTypeFromSlug(AgentTypeSlug(agentType))
		require.True(t, ok, agentType)
		assert.Equal(t, agentType, got)
	}
	assert.Equal(t, "claude-code", AgentTypeSlug(AgentTypeClaudeCode))
	assert.Equal(t, "grok_build", AgentTypeGrokBuild)
	assert.Equal(t, "grok-build", SignInClientID(AgentTypeGrokBuild))
	assert.Equal(t, "Grok Build", NewSignInClient(AgentTypeGrokBuild).ClientName)
	assert.Equal(t, "http://127.0.0.1/callback,http://localhost/callback", NewSignInClient(AgentTypeGrokBuild).RedirectURIs)
	assert.Equal(t, []string{"copilot", "GitHub Copilot"}, []string{SignInClientID(AgentTypeCopilot), NewSignInClient(AgentTypeCopilot).ClientName})
	assert.Equal(t, []string{"gemini-cli", "Gemini CLI"}, []string{SignInClientID(AgentTypeGeminiCLI), NewSignInClient(AgentTypeGeminiCLI).ClientName})
	for _, bad := range []string{"claude_code", "grok_build", "gemini_cli", "", "nope", "claude-code-x", "Claude-Code"} {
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
	require.NoError(t, EnsureSignInClients(db))
	get := func(clientID string) OAuthClient {
		var c OAuthClient
		require.NoError(t, db.Where("client_id = ?", clientID).First(&c).Error)
		return c
	}
	assert.True(t, get("ownerless").SelfRegistered)
	assert.False(t, get("owned").SelfRegistered)
	assert.False(t, get("claude-code").SelfRegistered, "seeded after the backfill")
	assert.Nil(t, get("claude-code").UserID)

}

// A start interrupted after AutoMigrate added self_registered (an index
// step failed, the process died) must not leave the ownerless clients
// written before it unmarked: the next start marks them (fail closed).
func TestBackfillSelfRegisteredAfterAnInterruptedStart(t *testing.T) {
	db := initModelsDB(t)
	insert := "INSERT INTO o_auth_clients (created_at, updated_at, client_id, client_secret, client_name, redirect_uris, user_id, self_registered) VALUES (CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, ?, '', ?, 'https://x.example/cb', NULL, false)"
	require.NoError(t, db.Exec(insert, "left-unmarked", "Left unmarked").Error)

	require.NoError(t, InitModels(db))
	var c OAuthClient
	require.NoError(t, db.Where("client_id = ?", "left-unmarked").First(&c).Error)
	assert.True(t, c.SelfRegistered)
	var signIn OAuthClient
	require.NoError(t, db.Where("client_id = ?", "codex").First(&signIn).Error)
	assert.False(t, signIn.SelfRegistered, "sign-in clients are provisioned")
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

// publishPack stores a pack whose current version is version.
func publishPack(t *testing.T, db *gorm.DB, id, version string) {
	t.Helper()
	require.NoError(t, db.Create(&PolicyPack{ID: id, Name: id, CurrentVersion: version}).Error)
	require.NoError(t, db.Create(&PolicyPackVersion{PackID: id, Version: version, Content: "{}", Checksum: "sum-" + version, PublishedAt: time.Now()}).Error)
}

func TestResolveAgentPolicy(t *testing.T) {
	db := initModelsDB(t)
	publishPack(t, db, "base", "1")
	publishPack(t, db, "p1", "2")
	p1, p2 := uint(1), uint(2)
	_, err := ResolveAgentPolicy(db, AgentTypeCodex, &p1, 0)
	assert.ErrorIs(t, err, ErrAgentPolicyAssignmentNotFound)

	require.NoError(t, db.Create(&AgentPolicyAssignment{AgentType: AgentTypeCodex, PackID: "base", PackVersion: "1"}).Error)
	require.NoError(t, db.Create(&AgentPolicyAssignment{AgentType: AgentTypeCodex, ProjectID: &p1, PackID: "p1", PackVersion: "2"}).Error)
	assert.Error(t, db.Create(&AgentPolicyAssignment{AgentType: AgentTypeCodex, PackID: "again", PackVersion: "1"}).Error, "one Studio-wide assignment")
	assert.Error(t, db.Create(&AgentPolicyAssignment{AgentType: AgentTypeCodex, ProjectID: &p1, PackID: "again", PackVersion: "1"}).Error, "one per project")

	a, err := ResolveAgentPolicy(db, AgentTypeCodex, &p1, 0)
	require.NoError(t, err)
	assert.Equal(t, "p1", a.PackID)
	a, err = ResolveAgentPolicy(db, AgentTypeCodex, &p2, 0)
	require.NoError(t, err)
	assert.Equal(t, "base", a.PackID, "no override: the Studio-wide one")
	a, err = ResolveAgentPolicy(db, AgentTypeCodex, nil, 0)
	require.NoError(t, err)
	assert.Equal(t, "base", a.PackID)
	_, err = ResolveAgentPolicy(db, AgentTypeClaudeCode, &p1, 0)
	assert.ErrorIs(t, err, ErrAgentPolicyAssignmentNotFound)
}

// Project and agent type, then the project's own, then Studio-wide; every
// combination of the three present, whatever order they were created in.
func TestResolveAgentPolicyOrder(t *testing.T) {
	p1, p2 := uint(1), uint(2)
	rows := []AgentPolicyAssignment{
		{AgentType: AgentTypeCodex, PackID: "studio-wide", PackVersion: "1"},
		{ProjectID: &p1, PackID: "project", PackVersion: "1"},
		{AgentType: AgentTypeCodex, ProjectID: &p1, PackID: "both", PackVersion: "1"},
	}
	for present := range 8 {
		db := initModelsDB(t)
		for i := range rows {
			publishPack(t, db, rows[i].PackID, "1")
		}
		want := ""
		for i := range rows {
			if present&(1<<i) != 0 {
				row := rows[i]
				require.NoError(t, db.Create(&row).Error)
				want = row.PackID
			}
		}
		check := func(agentType string, project *uint, want string) {
			t.Helper()
			a, err := ResolveAgentPolicy(db, agentType, project, 0)
			if want == "" {
				assert.ErrorIs(t, err, ErrAgentPolicyAssignmentNotFound, "present %03b", present)
				return
			}
			require.NoError(t, err, "present %03b", present)
			assert.Equal(t, want, a.PackID, "present %03b", present)
		}
		studioWide, project := "", ""
		if present&1 != 0 {
			studioWide = "studio-wide"
		}
		if present&2 != 0 {
			project = "project"
		}
		check(AgentTypeCodex, &p1, want)
		check(AgentTypeCodex, &p2, studioWide)
		check(AgentTypeCodex, nil, studioWide)
		check(AgentTypeClaudeCode, &p1, project)
		check(AgentTypeClaudeCode, nil, "")
		// Not a sign-in token: no policy, not even the project's.
		check("", &p1, "")
		check("", nil, "")

		// The list an admin sees agrees with sign-in, project by project.
		var all []AgentPolicyAssignment
		require.NoError(t, db.Find(&all).Error)
		for _, agentType := range []string{AgentTypeCodex, AgentTypeClaudeCode} {
			listed := map[uint]string{}
			for _, e := range EffectiveAgentPolicies(all, agentType) {
				id := uint(0)
				if e.ProjectID != nil {
					id = *e.ProjectID
				}
				listed[id] = e.Assignment.PackID
			}
			for _, project := range []*uint{nil, &p1, &p2} {
				got := listed[0]
				if project != nil && listed[*project] != "" {
					got = listed[*project]
				}
				check(agentType, project, got)
			}
		}
		assert.Empty(t, EffectiveAgentPolicies(all, ""))
	}
}

// An assignment without a published pack is its own error, and does not fall
// back to a less specific one; a valid one gives the pack's current version,
// whatever the row says.
func TestResolveAgentPolicyNotPublished(t *testing.T) {
	db := initModelsDB(t)
	p1 := uint(1)
	publishPack(t, db, "real", "2")
	require.NoError(t, db.Create(&PolicyPack{ID: "draft", Name: "draft"}).Error)
	require.NoError(t, db.Create(&AgentPolicyAssignment{AgentType: AgentTypeCodex, PackID: "real", PackVersion: "1"}).Error)
	row := AgentPolicyAssignment{AgentType: AgentTypeCodex, ProjectID: &p1, PackID: "free text", PackVersion: "x"}
	require.NoError(t, db.Create(&row).Error)

	for _, pack := range []string{"free text", "draft"} {
		require.NoError(t, db.Model(&row).Update("pack_id", pack).Error)
		_, err := ResolveAgentPolicy(db, AgentTypeCodex, &p1, 0)
		assert.ErrorIs(t, err, ErrAgentPolicyNotPublished, pack)
		assert.NotErrorIs(t, err, ErrAgentPolicyAssignmentNotFound, pack)
	}
	a, err := ResolveAgentPolicy(db, AgentTypeCodex, nil, 0)
	require.NoError(t, err)
	assert.Equal(t, "2", a.PackVersion)
	assert.Equal(t, "sum-2", a.Checksum)

	var rows []AgentPolicyAssignment
	require.NoError(t, db.Order("id").Find(&rows).Error)
	require.NoError(t, SetCurrentPolicyVersions(db, rows))
	assert.False(t, rows[0].Invalid)
	assert.True(t, rows[1].Invalid)
	assert.Equal(t, "2", rows[0].PackVersion, "the pack's current one")
}

func TestAgentPolicyAssignmentTargets(t *testing.T) {
	db := initModelsDB(t)
	p1 := uint(1)
	assert.ErrorIs(t, db.Create(&AgentPolicyAssignment{PackID: "x", PackVersion: "1"}).Error, ErrAgentPolicyAssignmentTarget)
	require.NoError(t, db.Create(&AgentPolicyAssignment{ProjectID: &p1, PackID: "x", PackVersion: "1"}).Error)
	assert.Error(t, db.Create(&AgentPolicyAssignment{ProjectID: &p1, PackID: "y", PackVersion: "1"}).Error, "one for the project")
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

// Seeding never fails a start: a soft-deleted sign-in client counts (the
// agent type stays without one), and a row already holding a sign-in
// client_id is left alone (SQLite and Postgres).
func TestEnsureSignInClients_SoftDeletedAndTakenClientID(t *testing.T) {
	appKindDBs(t, func(t *testing.T, db *gorm.DB) {
		require.NoError(t, EnsureSignInClients(db))
		require.NoError(t, db.Where("agent_type = ?", AgentTypeClaudeCode).Delete(&OAuthClient{}).Error)
		require.NoError(t, EnsureSignInClients(db), "a soft-deleted sign-in client")
		var n int64
		require.NoError(t, db.Model(&OAuthClient{}).Where("agent_type = ?", AgentTypeClaudeCode).Count(&n).Error)
		assert.Zero(t, n, "not seeded again")

		// The codex client_id held by a row that is not its sign-in client.
		require.NoError(t, db.Unscoped().Where("agent_type = ?", AgentTypeCodex).Delete(&OAuthClient{}).Error)
		require.NoError(t, db.Create(&OAuthClient{ClientID: SignInClientID(AgentTypeCodex), ClientName: "taken", RedirectURIs: "https://x.example/cb"}).Error)
		require.NoError(t, EnsureSignInClients(db), "the client_id is taken")
		var c OAuthClient
		require.NoError(t, db.Where("client_id = ?", SignInClientID(AgentTypeCodex)).First(&c).Error)
		assert.Equal(t, "taken", c.ClientName)
		assert.False(t, c.IsSignInClient())
	})
}

// Codex's gateway login redirects to /callback; earlier builds registered
// /auth/callback. Only a list that is exactly that default is replaced.
func TestEnsureSignInClients_CodexRedirects(t *testing.T) {
	const old = "http://127.0.0.1/auth/callback,http://localhost/auth/callback"
	const now = "http://127.0.0.1/callback,http://localhost/callback"
	appKindDBs(t, func(t *testing.T, db *gorm.DB) {
		redirects := func(agentType string) string {
			var c OAuthClient
			require.NoError(t, db.Unscoped().Where("agent_type = ?", agentType).First(&c).Error)
			return c.RedirectURIs
		}
		require.NoError(t, EnsureSignInClients(db))
		assert.Equal(t, now, redirects(AgentTypeCodex), "a new client")

		for _, tc := range []struct{ name, stored, want string }{
			{"the old default", old, now},
			{"a path added", old + ",http://127.0.0.1/other", old + ",http://127.0.0.1/other"},
			{"a host removed", "http://127.0.0.1/auth/callback", "http://127.0.0.1/auth/callback"},
			{"reordered", "http://localhost/auth/callback,http://127.0.0.1/auth/callback", "http://localhost/auth/callback,http://127.0.0.1/auth/callback"},
		} {
			require.NoError(t, db.Model(&OAuthClient{}).Where("agent_type = ?", AgentTypeCodex).Update("redirect_uris", tc.stored).Error)
			for range 2 {
				require.NoError(t, EnsureSignInClients(db))
				assert.Equal(t, tc.want, redirects(AgentTypeCodex), tc.name)
			}
		}

		// Another agent type's client is not Codex's, whatever it lists.
		require.NoError(t, db.Model(&OAuthClient{}).Where("agent_type = ?", AgentTypeGeneric).Update("redirect_uris", old).Error)
		// A removed client stays removed, and as it was.
		require.NoError(t, db.Model(&OAuthClient{}).Where("agent_type = ?", AgentTypeCodex).Update("redirect_uris", old).Error)
		require.NoError(t, db.Where("agent_type = ?", AgentTypeCodex).Delete(&OAuthClient{}).Error)
		require.NoError(t, EnsureSignInClients(db))
		assert.Equal(t, old, redirects(AgentTypeGeneric))
		assert.Equal(t, old, redirects(AgentTypeCodex))
		var n int64
		require.NoError(t, db.Model(&OAuthClient{}).Where("agent_type = ?", AgentTypeCodex).Count(&n).Error)
		assert.Zero(t, n)
	})
}
