package vertexVendor

import (
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/models"
	googleaiVendor "github.com/TykTechnologies/midsommar/v2/vendors/googleai"
)

func TestInteractionsRefused(t *testing.T) {
	llm := &models.LLM{Vendor: models.VERTEX, APIEndpoint: "p:global"}
	const path = "/v1beta1/projects/p/locations/global/"
	for _, stream := range []bool{false, true} {
		err := (&Vertex{}).ProxyScreenRequest(llm, httptest.NewRequest("POST", "/llm/rest/v"+path+"interactions", nil), stream)
		assert.ErrorIs(t, err, googleaiVendor.ErrInteractionsUnsupported)
	}
	assert.NoError(t, (&Vertex{}).ProxyScreenRequest(llm, httptest.NewRequest("POST", "/llm/rest/v"+path+"publishers/google/models/m:generateContent", nil), false))
}
