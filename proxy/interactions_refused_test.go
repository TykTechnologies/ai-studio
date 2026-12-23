package proxy

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Google's Interactions API is refused on every native route, streamed or
// not: its usage is not read, so the call would go upstream unmetered.
func TestGoogleInteractionsRefusedOnEveryRoute(t *testing.T) {
	t.Parallel()
	for vendor, path := range map[models.Vendor]string{
		models.GOOGLEAI: "/v1beta/interactions",
		models.VERTEX:   "/v1beta1/projects/p/locations/global/interactions",
	} {
		h := newFailoverHarness(t, serveOpenAIText("never"), serveOpenAIText("never"), asVendor(vendor))
		for _, route := range []string{"rest", "stream", "call"} {
			for _, stream := range []bool{false, true} {
				name := fmt.Sprintf("%s/%s/stream=%v", vendor, route, stream)
				resp, got := h.post("/llm/"+route+"/primary"+path, fmt.Sprintf(`{"model":"gemini-3.1-flash-lite","input":"hi","stream":%v}`, stream))
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode, "%s: %s", name, got)
				assert.Contains(t, string(got), "Interactions API", name)
				assert.Contains(t, string(got), "generateContent", name)
			}
		}
		assert.Empty(t, h.primaryVendor.calls(), "%s: the call reached the vendor", vendor)
		assert.Empty(t, h.fallbackVendor.calls(), "%s: the call reached the fallback", vendor)
	}
}
