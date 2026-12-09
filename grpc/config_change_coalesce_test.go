package grpc

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A burst of configuration changes (a project asset change updates every
// member App, one system.app.updated each) costs a bounded number of
// checksum recomputes: the first at once, the rest of the window in one
// more. A change after a quiet window recomputes at once again.
func TestConfigChangeBurstIsCoalesced(t *testing.T) {
	server, _ := setupTestServer(t, nil)
	old := configRecomputeWindow
	configRecomputeWindow = 300 * time.Millisecond
	t.Cleanup(func() { configRecomputeWindow = old })
	bus := eventbridge.NewBus()
	server.eventBus = bus
	server.subscribeToConfigChanges()
	recomputes := func() int64 { return server.configCoalesce.recomputes.Load() }

	for i := 0; i < 500; i++ {
		bus.Publish(eventbridge.Event{ID: "app", Topic: topicAppUpdated, Origin: "studio-1"})
	}
	require.Eventually(t, func() bool { return recomputes() == 2 }, 5*time.Second, 20*time.Millisecond,
		"500 App changes: one recompute at once and one for the rest")
	time.Sleep(2 * configRecomputeWindow)
	assert.EqualValues(t, 2, recomputes(), "nothing more is scheduled")

	bus.Publish(eventbridge.Event{ID: "llm", Topic: topicLLMUpdated, Origin: "studio-1"})
	require.Eventually(t, func() bool { return recomputes() == 3 }, configRecomputeWindow/2, 10*time.Millisecond,
		"a change after a quiet window recomputes at once")
}
