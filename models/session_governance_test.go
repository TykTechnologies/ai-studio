package models_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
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
