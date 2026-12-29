package analytics

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
)

const shopURL = "https://github.com/acme/shop"

// Studio's own gateway stores the repository of a call from a client that is no
// known agent, and splits a session by repository.
func TestRecordExchange_Repositories(t *testing.T) {
	db := edgeBatchSQLite(t)
	require.NoError(t, Migrate(db))
	SetHandler(edgeBatchHandler(t, db))
	t.Cleanup(ResetHandler)

	record := func(ref vcsref.Reference, proxied bool) {
		id := &authidentity.Identity{IdentityContext: authidentity.IdentityContext{AppID: 1, UserID: 2, SessionID: "s"}}
		ctx := vcsref.With(authidentity.With(context.Background(), id), ref)
		rec := &models.LLMChatRecord{AppID: 1, Name: "m", Cost: 10000, Currency: "USD", TimeStamp: time.Now()}
		if proxied {
			RecordExchange(ctx, &models.ProxyLog{AppID: 1, TimeStamp: rec.TimeStamp}, rec)
		} else {
			RecordChatRecord(ctx, rec)
		}
	}
	record(vcsref.Reference{Type: "git", Repository: shopURL, Revision: "a (b)"}, true)
	record(vcsref.Reference{Type: "git", Repository: shopURL + "2", Revision: "c"}, true)
	record(vcsref.Reference{Type: "git", Repository: shopURL, Revision: "d"}, true)
	record(vcsref.Reference{}, true)
	record(vcsref.Reference{Type: "git", Repository: shopURL, Revision: "judge"}, false) // a guardrail judge's call

	var recs []models.LLMChatRecord
	var of []models.WorkUnitRepository
	require.Eventually(t, func() bool {
		return db.Order("id").Find(&recs).Error == nil && len(recs) == 5 &&
			db.Order("repository_id").Find(&of).Error == nil && len(of) == 2 && of[0].LastRevision == "d"
	}, 5*time.Second, 20*time.Millisecond)
	require.NotNil(t, recs[0].VCSRepositoryID)
	require.NotNil(t, recs[1].VCSRepositoryID)
	assert.Equal(t, "a (b)", recs[0].VCSRevision)
	assert.NotEqual(t, *recs[0].VCSRepositoryID, *recs[1].VCSRepositoryID)
	assert.Equal(t, recs[0].VCSRepositoryID, recs[2].VCSRepositoryID)
	for _, r := range recs[3:] {
		assert.Nil(t, r.VCSRepositoryID)
		assert.Empty(t, r.VCSRevision)
	}
	assert.Equal(t, "a (b)", of[0].FirstRevision)
	assert.Equal(t, "c", of[1].FirstRevision)
}

// Repositories that cannot be written cost only the reference, never spend.
func TestRepositories_FailureKeepsTheRecord(t *testing.T) {
	db := edgeBatchSQLite(t)
	h := edgeBatchHandler(t, db) // without the repositories' table
	b := testEdgeBatch("k")
	b.ChatRecords[0].VCS = vcsref.Reference{Type: "git", Repository: shopURL, Revision: "a"}
	stored, err := h.RecordEdgeBatch(context.Background(), b)
	require.NoError(t, err)
	assert.True(t, stored)
	var rec models.LLMChatRecord
	require.NoError(t, db.First(&rec).Error)
	assert.Nil(t, rec.VCSRepositoryID)
	assert.Empty(t, rec.VCSRevision)
	assert.Equal(t, 1500.0, rec.Cost)

	// Once the table is there, the next call has its repository.
	require.NoError(t, db.AutoMigrate(&models.VCSRepository{}))
	next := &models.LLMChatRecord{VCS: b.ChatRecords[0].VCS}
	h.repositories.stamp(next, nil)
	assert.NotNil(t, next.VCSRepositoryID)
	assert.Equal(t, "a", next.VCSRevision)
}
