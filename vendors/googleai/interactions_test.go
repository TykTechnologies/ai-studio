package googleaiVendor

import (
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/models"
)

func TestInteractionsRefused(t *testing.T) {
	for path, refused := range map[string]bool{
		"/llm/rest/gem/v1beta/interactions":                                              true,
		"/llm/rest/gem/interactions":                                                     true,
		"/llm/rest/gem/v1beta/interactions/":                                             true,
		"/llm/rest/gem/v1beta//Interactions":                                             true,
		"/llm/rest/gem/v1beta/%69nteractions":                                            true,
		"/llm/rest/gem/v1beta%2Finteractions":                                            true,
		"/llm/rest/gem/v1beta/interactions:create":                                       true,
		"/llm/rest/gem/v1beta/interactions/i_1/cancel":                                   true,
		"/llm/rest/gem/v1beta1/projects/p/locations/global/interactions":                 true,
		"/v1beta/interactions":                                                           true,
		"/llm/rest/interactions/v1beta/models/m:generateContent":                         false, // the LLM's slug
		"/llm/rest/gem/v1beta/models/interactions:generateContent":                       false,
		"/llm/rest/gem/v1/projects/interactions/locations/l/models/m:generateContent":    false,
		"/llm/rest/gem/v1beta/models/gemini-3.1-flash-lite:generateContent":              false,
		"/llm/rest/gem/v1beta/models/gemini-3.1-flash-lite:countTokens":                  false,
		"/llm/rest/gem/v1beta/models/gemini-3.1-flash-lite-interactions:generateContent": false,
	} {
		err := New().ProxyScreenRequest(&models.LLM{}, httptest.NewRequest("POST", path, nil), false)
		if refused {
			assert.ErrorIs(t, err, ErrInteractionsUnsupported, path)
		} else {
			assert.NoError(t, err, path)
		}
	}

	// On the stream route too, rather than "streaming is required".
	err := New().ProxyScreenRequest(&models.LLM{}, httptest.NewRequest("POST", "/llm/stream/gem/v1beta/interactions", nil), true)
	assert.ErrorIs(t, err, ErrInteractionsUnsupported)
	assert.ErrorContains(t, err, "generateContent")
}
