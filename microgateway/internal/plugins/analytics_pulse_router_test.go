package plugins

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every field of a routing decision must survive the plugin hand-off and
// reach the pulse, or the hub's ProxyLog loses it. The Semantic Router's
// score and shadow route were once dropped here while the edge had them.
func TestAnalyticsPulsePlugin_RoutingDecisionReachesPulse(t *testing.T) {
	plugin := &AnalyticsPulsePlugin{
		config:        &PulsePluginConfig{MaxBufferSize: 100},
		edgeID:        "test-edge",
		edgeNamespace: "test",
		lastPulseTime: time.Now().Add(-time.Minute),
	}
	_, err := plugin.HandleAnalytics(context.Background(), &interfaces.AnalyticsData{
		LLMID: 7, AppID: 5, ModelName: "gpt-4o-mini", Vendor: "openai", RequestID: "req-routed",
		StatusCode: 200, Timestamp: time.Now(),
		RouterKind: "semantic_router", RouterSlug: "smart", RouterPool: "cheap",
		Route: "chat", RouteReason: "embedding",
		RouterSourceModel: "auto", RouterTargetModel: "gpt-4o-mini", RouterSelectionAlgo: "round_robin",
		RouteScore: 0.91, ShadowRoute: "complex",
	}, nil)
	require.NoError(t, err)

	pulse := plugin.buildPulseMessage(plugin.analyticsBuffer, plugin.analyticsMetadata, nil, nil, nil, nil, 1)
	require.Len(t, pulse.AnalyticsEvents, 1)
	ev := pulse.AnalyticsEvents[0]
	assert.Equal(t, "semantic_router", ev.RouterKind)
	assert.Equal(t, "smart", ev.RouterSlug)
	assert.Equal(t, "cheap", ev.RouterPool)
	assert.Equal(t, "chat", ev.Route)
	assert.Equal(t, "embedding", ev.RouteReason)
	assert.Equal(t, "auto", ev.RouteSourceModel)
	assert.Equal(t, "gpt-4o-mini", ev.RouteTargetModel)
	assert.Equal(t, "round_robin", ev.RouteSelection)
	assert.InDelta(t, 0.91, ev.RouteScore, 1e-9)
	assert.Equal(t, "complex", ev.ShadowRoute)
}

// Who the call was for and the agent that made it, when an auth plugin said,
// survive the plugin hand-off and reach the pulse.
func TestAnalyticsPulsePlugin_IdentityReachesPulse(t *testing.T) {
	plugin := &AnalyticsPulsePlugin{
		config:        &PulsePluginConfig{MaxBufferSize: 100},
		edgeID:        "test-edge",
		edgeNamespace: "test",
		lastPulseTime: time.Now().Add(-time.Minute),
	}
	_, err := plugin.HandleAnalytics(context.Background(), &interfaces.AnalyticsData{
		LLMID: 7, AppID: 5, ModelName: "gpt-4o-mini", Vendor: "openai", RequestID: "req-delegated",
		StatusCode: 200, Timestamp: time.Now(),
		OnBehalfOf: "alice@example.com", ActingAgent: "agent-7",
		Identity: &authidentity.IdentityContext{
			AppID: 5, CredentialType: authidentity.CredentialJWT,
			Subject: &authidentity.Principal{ID: "alice@example.com", Verification: authidentity.VerificationVerified},
			Actor:   &authidentity.Principal{ID: "agent-7", Verification: authidentity.VerificationVerified},
		},
	}, nil)
	require.NoError(t, err)

	pulse := plugin.buildPulseMessage(plugin.analyticsBuffer, plugin.analyticsMetadata, nil, nil, nil, nil, 1)
	require.Len(t, pulse.AnalyticsEvents, 1)
	assert.Equal(t, "alice@example.com", pulse.AnalyticsEvents[0].OnBehalfOf)
	assert.Equal(t, "agent-7", pulse.AnalyticsEvents[0].ActingAgent)

	// The identity context rides along, with its derived values.
	id := pulse.AnalyticsEvents[0].Identity
	require.NotNil(t, id)
	assert.Equal(t, "1", id.ContractVersion)
	assert.Equal(t, "alice@example.com", id.Subject.Id)
	assert.Equal(t, "verified", id.Subject.Verification)
	assert.Equal(t, "agent-7", id.Actor.Id)
	assert.Equal(t, "delegated", id.Assurance)
	assert.Equal(t, "on_behalf_of", id.DelegationMode)
	assert.Equal(t, uint32(1), id.DelegationDepth)
	assert.Equal(t, uint64(5), id.AppId)
}

// A request nothing authenticated sends no identity context.
func TestAnalyticsPulsePlugin_NoIdentityNoContext(t *testing.T) {
	plugin := &AnalyticsPulsePlugin{
		config:        &PulsePluginConfig{MaxBufferSize: 100},
		edgeID:        "test-edge",
		edgeNamespace: "test",
		lastPulseTime: time.Now().Add(-time.Minute),
	}
	_, err := plugin.HandleAnalytics(context.Background(), &interfaces.AnalyticsData{
		LLMID: 7, AppID: 5, ModelName: "gpt-4o-mini", Vendor: "openai", RequestID: "req-anon",
		StatusCode: 200, Timestamp: time.Now(),
	}, nil)
	require.NoError(t, err)
	pulse := plugin.buildPulseMessage(plugin.analyticsBuffer, plugin.analyticsMetadata, nil, nil, nil, nil, 1)
	require.Len(t, pulse.AnalyticsEvents, 1)
	assert.Nil(t, pulse.AnalyticsEvents[0].Identity)
}
