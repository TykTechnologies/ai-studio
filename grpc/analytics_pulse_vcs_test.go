package grpc

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// The hub cleans what an edge sends once more, on both ingestion paths. A call
// from an edge that does not send a repository is stored as before.
func TestSendAnalyticsPulse_Repository(t *testing.T) {
	const secret = "s3cretZQ"
	for _, bootID := range []string{"", "boot-1"} {
		t.Run("boot="+bootID, func(t *testing.T) {
			db := setupPulseTestDB(t)
			require.NoError(t, analytics.Migrate(db))
			server := setupControlServer(t, db)
			event := func(repository, revision string) *pb.AnalyticsEvent {
				return &pb.AnalyticsEvent{RequestId: "r", AppId: 1, LlmId: 11, ModelName: "gpt-6", Vendor: "openai", StatusCode: 200,
					TotalTokens: 15, Cost: 100, Timestamp: timestamppb.New(time.Now()), VcsType: "GIT", VcsRepository: repository, VcsRevision: revision}
			}
			resp, err := server.SendAnalyticsPulse(requestCtx("test"), &pb.AnalyticsPulse{EdgeId: "edge-1", EdgeNamespace: "test",
				SequenceNumber: 1, TotalRecords: 4, BootId: bootID, AnalyticsEvents: []*pb.AnalyticsEvent{
					event("https://ci:"+secret+"@GitHub.com/acme/shop.git?t="+secret, "a1"), event("https://github.com/acme/shop", "a\x00b"),
					event("https://ci:1/"+secret+"@github.com/acme/shop", "a1"), event("", "a1"),
				}})
			require.NoError(t, err)
			require.True(t, resp.Success)

			var recs []models.LLMChatRecord
			require.Eventually(t, func() bool { return db.Order("id").Find(&recs).Error == nil && len(recs) == 4 }, 5*time.Second, 20*time.Millisecond)
			var repos []models.VCSRepository
			require.NoError(t, db.Find(&repos).Error)
			require.Len(t, repos, 1)
			assert.Equal(t, "https://github.com/acme/shop", repos[0].URL)
			assert.Equal(t, "git", repos[0].Type)
			for i, revision := range []string{"a1", ""} {
				require.NotNil(t, recs[i].VCSRepositoryID)
				assert.Equal(t, repos[0].ID, *recs[i].VCSRepositoryID)
				assert.Equal(t, revision, recs[i].VCSRevision)
			}
			for _, r := range recs[2:] {
				assert.Nil(t, r.VCSRepositoryID)
				assert.Empty(t, r.VCSRevision)
			}
		})
	}
}
