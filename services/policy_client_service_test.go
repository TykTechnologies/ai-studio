package services

import (
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPolicyClientState(t *testing.T) {
	const h, m = time.Hour, time.Minute
	pack := func(version string) *models.AgentPolicyAssignment {
		return &models.AgentPolicyAssignment{PackID: "eng", PackVersion: version}
	}
	assignedAt := time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		served, token string // versions of eng; "": none, "-": never asked
		ttl           time.Duration
		issued, now   time.Duration // since the token's version was assigned
		assigned      *models.AgentPolicyAssignment
		want          PolicyState
	}{
		{"served the assigned version", "1", "1", h, 0, m, pack("1"), PolicyStateCurrent},
		{"current long after the last token", "1", "1", h, 0, 99 * h, pack("1"), PolicyStateCurrent},
		{"never asked", "-", "1", h, 5 * h, 5 * h, pack("1"), PolicyStateUnknown},
		{"never asked, none assigned", "-", "", h, 0, m, nil, PolicyStateNone},
		{"told that there is none", "", "", h, 0, m, nil, PolicyStateNone},
		{"the pack has no version", "1", "1", h, 0, m, &models.AgentPolicyAssignment{PackID: "eng", PackVersion: "1", Invalid: true}, PolicyStateUnknown},

		{"published, no token since", "1", "1", h, 0, 30 * m, pack("2"), PolicyStatePending},
		{"published, no token since, the last one expired", "1", "1", h, 0, h, pack("2"), PolicyStateNotInUse},
		{"published, a token since", "1", "2", h, 0, 30 * m, pack("2"), PolicyStatePending},
		{"rolled back to what it has", "1", "2", h, 5 * h, 5 * h, pack("1"), PolicyStateCurrent},
		{"rolled back, and it has the later one", "2", "1", h, 0, m, pack("1"), PolicyStatePending},
		{"assignment removed", "1", "1", h, 0, m, nil, PolicyStatePending},
		{"assignment removed, in use since", "1", "", h, 2 * h, 2 * h, nil, PolicyStateBehind},
		{"assigned for the first time", "", "", h, 0, m, pack("1"), PolicyStatePending},
		{"published again while it was behind", "1", "2", h, 2 * h, 2 * h, pack("3"), PolicyStateBehind},

		// Tokens of 5 minutes.
		{"5 min, in use", "1", "2", 5 * m, 70 * m, 74 * m, pack("2"), PolicyStatePending},
		{"5 min, in use for 1 h 15", "1", "2", 5 * m, 70 * m, 75 * m, pack("2"), PolicyStateBehind},
		{"5 min, switched off after 10 min", "1", "2", 5 * m, 10 * m, 12 * m, pack("2"), PolicyStatePending},
		{"5 min, switched off after 10 min, later", "1", "2", 5 * m, 10 * m, 9 * h, pack("2"), PolicyStateNotInUse},
		{"5 min, switched off just before an hour", "1", "2", 5 * m, h - 1, 9 * h, pack("2"), PolicyStateNotInUse},
		{"5 min, a token after an hour", "1", "2", 5 * m, h, 9 * h, pack("2"), PolicyStateBehind},
		// Of an hour.
		{"1 h, before 1 h 15", "1", "2", h, h, h + 15*m - 1, pack("2"), PolicyStatePending},
		{"1 h, at 1 h 15", "1", "2", h, h, h + 15*m, pack("2"), PolicyStateBehind},
		{"1 h, switched off", "1", "2", h, 0, 9 * h, pack("2"), PolicyStateNotInUse},
		// Of a day.
		{"24 h, the first token", "1", "2", 24 * h, 0, 23 * h, pack("2"), PolicyStatePending},
		{"24 h, before 24 h 15", "1", "2", 24 * h, 24 * h, 24*h + 15*m - 1, pack("2"), PolicyStatePending},
		{"24 h, at 24 h 15", "1", "2", 24 * h, 24 * h, 24*h + 15*m, pack("2"), PolicyStateBehind},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := models.PolicyClient{AssignedAt: assignedAt, TokenIssuedAt: assignedAt.Add(tc.issued), TokenTTLSeconds: int(tc.ttl.Seconds())}
			if tc.token != "" {
				c.AssignedPackID, c.AssignedVersion = "eng", tc.token
			}
			if tc.served != "-" {
				c.ServedAt = &assignedAt
			}
			if tc.served != "" && tc.served != "-" {
				c.ServedPackID, c.ServedVersion = "eng", tc.served
			}
			assert.Equal(t, tc.want, policyClientState(c, tc.assigned, assignedAt.Add(tc.now)))
			// The client's own word changes nothing.
			c.ReportedETag = `"sha256:else"`
			assert.Equal(t, tc.want, policyClientState(c, tc.assigned, assignedAt.Add(tc.now)))
		})
	}
}

// policySignIns signs users in as coding agents, through the token service.
type policySignIns struct {
	db     *gorm.DB
	tokens *OAuthTokenService
	packs  *PolicyPackService
	user   models.User
}

func newPolicySignIns(t *testing.T, db *gorm.DB) *policySignIns {
	t.Helper()
	require.NoError(t, models.EnsureAgentTypes(db))
	require.NoError(t, models.EnsureSignInClients(db))
	s := &policySignIns{db: db, tokens: NewOAuthTokenService(db, time.Hour, 48*time.Hour), packs: NewPolicyPackService(db),
		user: models.User{Email: "ada@example.com", Name: "Ada"}}
	require.NoError(t, db.Create(&s.user).Error)
	for _, id := range []string{"eng", "team"} {
		_, err := s.packs.Create(id, id, "")
		require.NoError(t, err)
		s.publish(t, id, "one")
	}
	return s
}

func (s *policySignIns) publish(t *testing.T, id, command string) {
	t.Helper()
	_, err := s.packs.Publish(id, []byte(`{"schema_version":1,"permissions":{"deny":["shell:`+command+`"]}}`), s.user.ID)
	require.NoError(t, err)
}

func (s *policySignIns) signIn(t *testing.T, agentType string, userID uint) (*IssuedTokens, *models.AccessToken) {
	t.Helper()
	row, code, err := NewAuthCodeService(s.db).CreateAuthCode(CreateAuthCodeArgs{
		ClientID: models.SignInClientID(agentType), UserID: userID, RedirectURI: "http://127.0.0.1/callback",
		Scope: models.SignInScope, ExpiresIn: time.Minute, CodeChallenge: "c", CodeChallengeMethod: "S256",
	})
	require.NoError(t, err)
	issued, err := s.tokens.RedeemAuthCode(code, row)
	require.NoError(t, err)
	return issued, s.token(t, issued)
}

func (s *policySignIns) token(t *testing.T, issued *IssuedTokens) *models.AccessToken {
	t.Helper()
	token, err := NewAccessTokenService(s.db).GetValidAccessTokenByToken(issued.AccessToken)
	require.NoError(t, err)
	return token
}

func (s *policySignIns) refresh(t *testing.T, issued *IssuedTokens) (*IssuedTokens, *models.AccessToken) {
	t.Helper()
	rt, err := s.tokens.FindRefreshToken(issued.RefreshToken)
	require.NoError(t, err)
	issued, err = s.tokens.Refresh(issued.RefreshToken, rt)
	require.NoError(t, err)
	return issued, s.token(t, issued)
}

// row is the row of token's sign-in; ok is false if there is none.
func (s *policySignIns) row(t *testing.T, token *models.AccessToken) (c models.PolicyClient, ok bool) {
	t.Helper()
	res := s.db.Where("family_id = ?", token.FamilyID).Limit(1).Find(&c)
	require.NoError(t, res.Error)
	return c, res.RowsAffected == 1
}

func (s *policySignIns) list(t *testing.T, f PolicyClientFilter) []PolicyClientStatus {
	t.Helper()
	out, total, err := ListPolicyClients(s.db, f, 0, 0)
	require.NoError(t, err)
	require.Len(t, out, total)
	return out
}

func TestPolicyClients_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newPolicySignIns(t, db)
		_, err := s.packs.Assign(models.AgentTypeClaudeCode, nil, "eng")
		require.NoError(t, err)

		issued, token := s.signIn(t, models.AgentTypeClaudeCode, s.user.ID)
		got := s.list(t, PolicyClientFilter{})
		require.Len(t, got, 1)
		assert.Equal(t, PolicyStateUnknown, got[0].State)
		assert.Equal(t, policyNoteNeverAsked, got[0].Note)
		assert.Equal(t, "Ada", got[0].UserName)
		assert.Equal(t, "ada@example.com", got[0].UserEmail)
		assert.Equal(t, &PolicyVersionRef{"eng", "1"}, got[0].Assigned)
		assert.Nil(t, got[0].Served)

		RecordPolicyServed(db, token, "eng", "1", models.PolicyViaManagedSettings, "")
		got = s.list(t, PolicyClientFilter{})
		assert.Equal(t, PolicyStateCurrent, got[0].State)
		assert.Equal(t, models.PolicyViaManagedSettings, got[0].ServedVia)
		assert.Empty(t, got[0].Note)

		// A publish: pending, and behind once the client went on without it.
		before, _ := s.row(t, token)
		s.publish(t, "eng", "two")
		assert.Equal(t, PolicyStatePending, s.list(t, PolicyClientFilter{})[0].State)
		issued, token = s.refresh(t, issued)
		row, _ := s.row(t, token)
		assert.Equal(t, "2", row.AssignedVersion)
		assert.Equal(t, "1", row.ServedVersion, "a token leaves what was served")
		assert.True(t, row.AssignedAt.After(before.AssignedAt))
		assert.True(t, row.ExpiresAt.After(before.ExpiresAt))
		require.NoError(t, db.Model(&models.PolicyClient{}).Where("family_id = ?", token.FamilyID).
			Updates(map[string]any{"assigned_at": time.Now().UTC().Add(-2 * time.Hour), "token_issued_at": time.Now().UTC().Add(-time.Minute)}).Error)
		assigned, _ := s.row(t, token)
		issued, token = s.refresh(t, issued)
		row, _ = s.row(t, token)
		assert.True(t, row.AssignedAt.Equal(assigned.AssignedAt), "since when is kept while the version is the same")
		assert.Equal(t, PolicyStateBehind, s.list(t, PolicyClientFilter{})[0].State)

		RecordPolicyServed(db, token, "eng", "2", models.PolicyViaManagedSettings, `"sha256:one"`)
		got = s.list(t, PolicyClientFilter{})
		assert.Equal(t, PolicyStateCurrent, got[0].State)
		assert.Equal(t, `"sha256:one"`, got[0].ReportedETag)

		// A late write of an older token changes nothing.
		late := row
		late.TokenIssuedAt, late.AssignedVersion = row.TokenIssuedAt.Add(-time.Hour), "1"
		require.NoError(t, models.SavePolicyClientToken(db, late))
		after, _ := s.row(t, token)
		assert.Equal(t, "2", after.AssignedVersion)
		assert.True(t, after.TokenIssuedAt.Equal(row.TokenIssuedAt))

		// A project's assignment replaces the Studio-wide one, and back.
		_, _, err = s.packs.Rollback("eng", "1", 1)
		require.NoError(t, err)
		assert.Equal(t, PolicyStatePending, s.list(t, PolicyClientFilter{})[0].State)
		RecordPolicyServed(db, token, "eng", "1", models.PolicyViaManagedSettings, "")
		assert.Equal(t, PolicyStateCurrent, s.list(t, PolicyClientFilter{})[0].State)

		// A sign-out removes the row.
		require.NoError(t, s.tokens.RevokeToken(models.SignInClientID(models.AgentTypeClaudeCode), issued.RefreshToken, ""))
		_, ok := s.row(t, token)
		assert.False(t, ok)
	})
}

func TestPolicyClients_Project(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newPolicySignIns(t, db)
		wide, err := s.packs.Assign(models.AgentTypeClaudeCode, nil, "eng")
		require.NoError(t, err)
		p := models.Project{Name: "Atlas", BudgetCode: "atlas"}
		require.NoError(t, db.Create(&p).Error)
		own, err := s.packs.Assign("", &p.ID, "team", models.AgentTypeCopilot)
		require.NoError(t, err)
		now := time.Now().UTC()
		require.NoError(t, db.Create(&models.PolicyClient{FamilyID: "f", UserID: s.user.ID, AgentType: models.AgentTypeClaudeCode, ProjectID: &p.ID,
			AssignedPackID: "team", AssignedVersion: "1", AssignedAt: now, TokenIssuedAt: now, TokenTTLSeconds: 3600,
			ServedPackID: "team", ServedVersion: "1", ServedAt: &now, ExpiresAt: now.Add(time.Hour)}).Error)

		state := func() PolicyClientStatus { return s.list(t, PolicyClientFilter{ProjectID: &p.ID})[0] }
		assert.Equal(t, PolicyStateCurrent, state().State)
		_, err = s.packs.Unassign(own.ID)
		require.NoError(t, err)
		assert.Equal(t, PolicyStatePending, state().State)
		assert.Equal(t, "eng", state().Assigned.PackID, "the less specific assignment applies")
		_, err = s.packs.Unassign(wide.ID)
		require.NoError(t, err)
		assert.Equal(t, PolicyStatePending, state().State)
		assert.Nil(t, state().Assigned)
		require.NoError(t, db.Model(&models.PolicyClient{}).Where("family_id = 'f'").Update("served_pack_id", "").Error)
		assert.Equal(t, PolicyStateNone, state().State)
	})
}

// A client that has the current policy asks again and again. That is written
// once per interval.
func TestPolicyClients_ConfirmationsAreRare(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newPolicySignIns(t, db)
		_, token := s.signIn(t, models.AgentTypeCodex, s.user.ID)
		at := time.Now().UTC().Truncate(time.Second)
		serve := func(after time.Duration, version, etag string) time.Duration {
			t.Helper()
			now := at.Add(after)
			require.NoError(t, models.SavePolicyClientServed(db, models.PolicyClient{FamilyID: token.FamilyID, UserID: s.user.ID,
				AgentType: token.AgentType, TokenIssuedAt: token.CreatedAt, ExpiresAt: token.ExpiresAt,
				ServedPackID: "eng", ServedVersion: version, ServedVia: models.PolicyViaConfigBundle, ServedAt: &now, ReportedETag: etag}))
			c, ok := s.row(t, token)
			require.True(t, ok)
			assert.Equal(t, version, c.ServedVersion)
			return c.ServedAt.Sub(at)
		}
		assert.Equal(t, time.Duration(0), serve(0, "1", ""))
		assert.Equal(t, time.Duration(0), serve(time.Minute, "1", ""))
		assert.Equal(t, time.Duration(0), serve(5*time.Minute, "1", ""))
		assert.Equal(t, 6*time.Minute, serve(6*time.Minute, "1", ""))
		assert.Equal(t, 7*time.Minute, serve(7*time.Minute, "2", ""), "another version is written at once")
		assert.Equal(t, 8*time.Minute, serve(8*time.Minute, "2", `"x"`), "so is another ETag")
	})
}

// Replicas issue tokens and serve one sign-in at once, also one that has no
// row yet.
func TestPolicyClients_Concurrent_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newPolicySignIns(t, db)
		_, token := s.signIn(t, models.AgentTypeClaudeCode, s.user.ID)
		require.NoError(t, db.Where("family_id = ?", token.FamilyID).Delete(&models.PolicyClient{}).Error)

		const n = 10
		pgtest.WarmPool(t, db, n)
		errs := pgtest.Concurrently(n, func(i int) error {
			now := time.Now()
			c := models.PolicyClient{FamilyID: token.FamilyID, UserID: s.user.ID, AgentType: token.AgentType,
				AssignedPackID: "eng", AssignedVersion: "1", TokenIssuedAt: now, TokenTTLSeconds: 3600, ExpiresAt: now.Add(time.Hour)}
			if i%2 == 0 {
				return models.SavePolicyClientToken(db, c)
			}
			c.ServedPackID, c.ServedVersion, c.ServedVia, c.ServedAt = "eng", "1", models.PolicyViaManagedSettings, &now
			return models.SavePolicyClientServed(db, c)
		})
		for _, err := range errs {
			require.NoError(t, err)
		}
		got := s.list(t, PolicyClientFilter{})
		require.Len(t, got, 1)
		require.NotNil(t, got[0].Served)
	})
}

// Claude Code signs in with a device code.
func TestPolicyClients_DeviceCode(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newPolicySignIns(t, db)
		_, err := s.packs.Assign(models.AgentTypeClaudeCode, nil, "eng")
		require.NoError(t, err)
		grants := NewDeviceGrantService(db, s.tokens)
		client := models.SignInClientID(models.AgentTypeClaudeCode)
		started, err := grants.Start(client, models.SignInScope)
		require.NoError(t, err)
		require.NoError(t, grants.Approve(started.UserCode, s.user.ID, 7))
		issued, err := grants.Poll(started.DeviceCode, client, nil)
		require.NoError(t, err)
		c, ok := s.row(t, s.token(t, issued))
		require.True(t, ok)
		assert.Equal(t, []string{"eng", "1"}, []string{c.AssignedPackID, c.AssignedVersion})
	})
}

func TestPolicyClients_WhoIsRecorded(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newPolicySignIns(t, db)
		other := models.User{Email: "bob@example.com", Name: "Bob"}
		require.NoError(t, db.Create(&other).Error)

		// OpenCode does not get its settings from Studio.
		_, openCode := s.signIn(t, models.AgentTypeOpenCode, s.user.ID)
		_, ok := s.row(t, openCode)
		assert.False(t, ok)

		_, claude := s.signIn(t, models.AgentTypeClaudeCode, s.user.ID)
		_, codex := s.signIn(t, models.AgentTypeCodex, other.ID)
		RecordPolicyServed(db, codex, "eng", "1", models.PolicyViaConfigBundle, strings.Repeat("x", 300)+"é\n")

		assert.Len(t, s.list(t, PolicyClientFilter{}), 2)
		assert.Len(t, s.list(t, PolicyClientFilter{State: PolicyStateNone}), 1)
		got := s.list(t, PolicyClientFilter{PackID: "eng"})
		require.Len(t, got, 1, "it still has the pack that is not assigned")
		assert.Equal(t, policyNoteCodex, got[0].Note)
		assert.Len(t, got[0].ReportedETag, 128)
		assert.Len(t, s.list(t, PolicyClientFilter{UserID: other.ID}), 1)
		assert.Len(t, s.list(t, PolicyClientFilter{AgentType: models.AgentTypeClaudeCode}), 1)
		page, total, err := ListPolicyClients(db, PolicyClientFilter{}, 1, 1)
		require.NoError(t, err)
		assert.Equal(t, 2, total)
		require.Len(t, page, 1)
		assert.Equal(t, claude.FamilyID, page[0].ID, "the newest token comes first")

		// A disabled user's sign-ins go, and those of others stay.
		_, err = s.tokens.RevokeUser(other.ID)
		require.NoError(t, err)
		_, ok = s.row(t, codex)
		assert.False(t, ok)
		_, ok = s.row(t, claude)
		assert.True(t, ok)

		// One that ended is not listed, and goes with the next sign-in.
		require.NoError(t, db.Model(&models.PolicyClient{}).Where("family_id = ?", claude.FamilyID).
			Update("expires_at", time.Now().UTC().Add(-time.Minute)).Error)
		assert.Empty(t, s.list(t, PolicyClientFilter{}))
		s.signIn(t, models.AgentTypeCodex, other.ID)
		_, ok = s.row(t, claude)
		assert.False(t, ok)
	})
}

// Neither a sign-in, a refresh, a fetch nor a sign-out depends on the table.
func TestPolicyClients_FailedWrites(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newPolicySignIns(t, db)
		require.NoError(t, db.Migrator().DropTable(&models.PolicyClient{}))
		issued, token := s.signIn(t, models.AgentTypeClaudeCode, s.user.ID)
		RecordPolicyServed(db, token, "eng", "1", models.PolicyViaManagedSettings, "")
		issued, _ = s.refresh(t, issued)
		require.NoError(t, s.tokens.RevokeToken(models.SignInClientID(models.AgentTypeClaudeCode), issued.RefreshToken, ""))
	})
}
