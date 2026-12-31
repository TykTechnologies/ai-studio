package models_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func TestSessionGovernanceOf_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		storeRepositories(t, db, 1, 9, sessionT0)
		call := func(user uint, session, parent, source, policy, version, verification string, repository uint, second int) *models.LLMChatRecord {
			r := sessionCall(1, user, session, parent, second)
			r.AgentTypeSource, r.ManagedPolicyID, r.ManagedPolicyVersion, r.ManagedPolicyVerification = source, policy, version, verification
			if repository != 0 {
				r.VCSRepositoryID = &repository
			}
			return r
		}
		flagged := call(2, "main", "", "declared", "acme", "3", "declared", 1, 1)
		flagged.AgentVersionFlag, flagged.AgentTypeMismatch = models.AgentVersionBelowMin, models.AgentTypeMismatchUnexpected
		sub := call(2, "sub", "main", "token", "lab", "", "verified", 2, 30)
		sub.AgentVersionFlag = models.AgentVersionBlocked
		other := call(3, "main", "", "registry", "others", "1", "verified", 3, 5) // another user's session of that name
		other.AgentTypeMismatch = models.AgentTypeMismatchUnknown
		storeCalls(t, db, flagged, call(2, "main", "", "detected", "acme", "3", "declared", 1, 2), call(2, "main", "", "declared", "", "", "", 0, 3), sub, other,
			call(4, "plain", "", "", "", "", "", 0, 1))
		of := func(user uint, session string, limit int) models.SessionGovernance {
			t.Helper()
			g, err := models.SessionGovernanceOf(db, sessionUnit(t, db, 1, user, session).ID, limit)
			require.NoError(t, err)
			return g
		}

		assert.Equal(t, models.SessionGovernance{
			AgentTypeSources: []string{"declared", "detected"}, // of its own calls
			VersionFlags:     []models.AgentVersionFlag{models.AgentVersionBelowMin, models.AgentVersionBlocked},
			TypeMismatches:   []models.AgentTypeMismatch{models.AgentTypeMismatchUnexpected},
			Policies: []models.SessionPolicy{{ID: "acme", Version: "3", Verification: "declared", Calls: 2},
				{ID: "lab", Verification: "verified", Calls: 1}},
			CallsWithoutPolicy: 1,
			Repositories:       []string{shop + "2", shop + "1"},
		}, of(2, "main", 5))
		assert.Equal(t, []string{"token"}, of(2, "sub", 5).AgentTypeSources)

		limited := of(2, "main", 1)
		assert.Len(t, limited.Policies, 1)
		assert.Equal(t, []string{shop + "2"}, limited.Repositories)
		assert.True(t, limited.MorePolicies && limited.MoreRepositories)

		plain := of(4, "plain", 5)
		assert.Empty(t, plain.AgentTypeSources)
		assert.Empty(t, plain.Policies)
		assert.Empty(t, plain.Repositories)
		assert.EqualValues(t, 1, plain.CallsWithoutPolicy)
	})
}

// Like a Microgateway, by the latest of the session's own calls that names a class.
func TestSessionAutonomy_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		call := func(user uint, session, parent string, autonomy models.Autonomy, second int) *models.LLMChatRecord {
			r := sessionCall(1, user, session, parent, second)
			r.Autonomy = autonomy
			return r
		}
		storeCalls(t, db,
			call(2, "resumed", "", models.AutonomyInteractive, 9), call(2, "resumed", "", models.AutonomyAutonomous, 1), call(2, "resumed", "", "", 12), call(2, "resumed", "", models.AutonomyUnknown, 13),
			call(3, "resumed", "", models.AutonomyAutonomous, 20), // another user's session of that name
			call(2, "job", "", models.AutonomyAutonomous, 1), call(2, "below", "job", models.AutonomyUnknown, 2),
			call(2, "quiet", "", "", 1), call(2, "started", "quiet", models.AutonomyAutonomous, 2))
		for _, c := range []struct {
			user    uint
			session string
			want    models.Autonomy
		}{
			{2, "resumed", models.AutonomyInteractive}, {3, "resumed", models.AutonomyAutonomous}, {2, "job", models.AutonomyAutonomous},
			{2, "below", ""}, {2, "quiet", ""}, {2, "started", models.AutonomyAutonomous},
		} {
			got, err := models.SessionAutonomy(db, sessionUnit(t, db, 1, c.user, c.session).ID)
			require.NoError(t, err)
			assert.Equal(t, c.want, got, "%s of user %d", c.session, c.user)
		}
		// The Microgateway uses agentident.KnownAutonomy for the same.
		for i, autonomy := range []models.Autonomy{"", models.AutonomyInteractive, models.AutonomySupervised, models.AutonomyAutonomous, models.AutonomyUnknown, "made-up"} {
			session, want := fmt.Sprint("only-", i), models.Autonomy("")
			if agentident.KnownAutonomy(string(autonomy)) {
				want = autonomy
			}
			storeCalls(t, db, call(2, session, "", autonomy, 1))
			got, err := models.SessionAutonomy(db, sessionUnit(t, db, 1, 2, session).ID)
			require.NoError(t, err)
			assert.Equal(t, want, got, "%q", autonomy)
		}
		got, err := models.SessionAutonomy(db, 9999)
		require.NoError(t, err)
		assert.Empty(t, got)
	})
}
