package services

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// TAS-135 LP4: the edge hands the analytics plugins the chat record's
// timings and the proxy log's attempt markers, and nothing when the proxy
// recorded none.
func TestPerformanceOf(t *testing.T) {
	yes := true
	ms := int64(42)
	model := "gpt-4o"
	router := uint(3)

	assert.Nil(t, performanceOf(nil, nil))
	assert.Nil(t, performanceOf(&models.ProxyLog{}, &models.LLMChatRecord{}), "nothing recorded: no record")

	p := performanceOf(&models.ProxyLog{RequestedModel: &model, GatewayRefused: &yes, RouterID: &router},
		&models.LLMChatRecord{Streaming: &yes, TTFTMS: &ms, OverheadResponseMS: &ms})
	if assert.NotNil(t, p) {
		assert.Equal(t, &yes, p.Streaming)
		assert.Equal(t, &ms, p.TTFTMS)
		assert.Equal(t, &ms, p.OverheadResponseMS)
		assert.Nil(t, p.ProviderMS)
		assert.Equal(t, &model, p.AttemptRequestedModel)
		assert.Equal(t, &yes, p.GatewayRefused)
		assert.Equal(t, &router, p.RouterID)
	}

	// A refusal has no chat record, only the markers.
	p = performanceOf(&models.ProxyLog{GatewayRefused: &yes}, nil)
	if assert.NotNil(t, p) {
		assert.Equal(t, &yes, p.GatewayRefused)
		assert.Nil(t, p.Streaming)
	}
}
