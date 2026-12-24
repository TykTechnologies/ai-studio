package vertexVendor

import (
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// A closed embedder leaves none of its gRPC connections behind, those of the
// embedding client included. Nothing is dialed before a call.
func TestClosedEmbeddersLeaveNoGoroutines(t *testing.T) {
	const n = 20
	before := runtime.NumGoroutine()
	for i := 0; i < n; i++ {
		e, err := (&Vertex{}).GetEmbedder(&models.EmbedderSpec{
			Vendor: models.VERTEX, Endpoint: "p:us-central1", Model: "text-embedding-005", APIKey: "ya29.dummy",
		})
		require.NoError(t, err)
		require.NoError(t, e.Close())
	}
	assert.Eventually(t, func() bool { return runtime.NumGoroutine() < before+n }, 10*time.Second, 10*time.Millisecond,
		"each embedder leaves goroutines behind")
}
