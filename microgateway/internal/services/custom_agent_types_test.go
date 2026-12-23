package services

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// A type deleted on the hub is not in the next snapshot, and the edge stops
// detecting it, the last one included. One it cannot use does not take the
// others with it.
func TestEdgeSync_CustomAgentTypes(t *testing.T) {
	t.Cleanup(func() { agentMatcher.Store(nil) })
	sync := NewEdgeSyncService(setupEdgeSyncTestDB(t), "ns")
	apply := func(version string, types ...*pb.CustomAgentTypeConfig) {
		t.Helper()
		require.NoError(t, sync.SyncConfiguration(&pb.ConfigurationSnapshot{
			Version: version, EdgeNamespace: "ns", SnapshotTime: timestamppb.Now(), CustomAgentTypes: types}))
	}
	detected := func(ua string) string {
		return InstalledAgentMatcher().Detect(http.Header{"User-Agent": {ua}}).Type
	}
	acme := &pb.CustomAgentTypeConfig{AgentType: "acme", UserAgentPattern: "acme-*"}
	other := &pb.CustomAgentTypeConfig{AgentType: "other", UserAgentPattern: "other-cli"}

	apply("1", acme, &pb.CustomAgentTypeConfig{AgentType: "bad", UserAgentPattern: "*"}, other)
	assert.Equal(t, "acme", detected("acme-cli/1.0"))
	assert.Equal(t, "other", detected("other-cli/1.0"))
	apply("2", other)
	assert.Empty(t, detected("acme-cli/1.0"), "deleted on the hub")
	assert.Equal(t, "other", detected("other-cli/1.0"))
	apply("3")
	assert.Empty(t, detected("other-cli/1.0"), "the last one deleted")
	assert.Equal(t, "claude_code", detected("claude-cli/2.1.355 (external, cli)"), "built in")
}
