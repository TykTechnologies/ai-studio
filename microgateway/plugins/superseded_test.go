package plugins

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// manifestClient is a stub plugin that answers GetManifest with manifest
// (or err) and counts its post_auth calls.
type manifestClient struct {
	pb.PluginServiceClient
	manifest string
	err      error
	postAuth int
}

func (c *manifestClient) GetManifest(context.Context, *pb.GetManifestRequest, ...grpc.CallOption) (*pb.GetManifestResponse, error) {
	if c.err != nil {
		return nil, c.err
	}
	return &pb.GetManifestResponse{Success: c.manifest != "", ManifestJson: c.manifest}, nil
}

func (c *manifestClient) ProcessPostAuth(context.Context, *pb.EnrichedRequest, ...grpc.CallOption) (*pb.PluginResponse, error) {
	c.postAuth++
	return &pb.PluginResponse{}, nil
}

// captureLog sends the global logger to a buffer for the test.
func captureLog(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })
	return &buf
}

// The Rate Limiter plugin is recognised by its manifest id, with a
// deprecation warning each time it loads; no other plugin is.
func TestSupersededByBuiltin(t *testing.T) {
	buf := captureLog(t)
	for _, tc := range []struct {
		name   string
		client *manifestClient
		want   bool
	}{
		{"rate limiter", &manifestClient{manifest: `{"id":"com.tyk.rate-limiter","version":"1.2.2"}`}, true},
		{"another plugin", &manifestClient{manifest: `{"id":"com.tyk.semantic-cache"}`}, false},
		{"no manifest", &manifestClient{}, false},
		{"manifest call fails", &manifestClient{err: errors.New("unimplemented")}, false},
		{"not JSON", &manifestClient{manifest: "{"}, false},
	} {
		assert.Equal(t, tc.want, supersededByBuiltin(tc.client, 7, "Rate Limiter"), tc.name)
	}
	assert.Equal(t, 1, strings.Count(buf.String(), "com.tyk.rate-limiter is deprecated"), buf.String())
	assert.Contains(t, buf.String(), "built-in rate limiting")
}

// A superseded plugin stays loaded but its hooks never run; the other
// plugins of the chain keep their order and still run.
func TestGetPluginsForLLM_SkipsSupersededPlugins(t *testing.T) {
	first, rateLimiter, last := &manifestClient{}, &manifestClient{}, &manifestClient{}
	pm := NewPluginManager(nil)
	var data []PluginData
	for i, c := range []*manifestClient{first, rateLimiter, last} {
		id := uint(i + 1)
		data = append(data, PluginData{ID: id, Name: "p", HookType: string(interfaces.HookTypePostAuth), IsActive: true})
		pm.loadedPlugins[id] = &LoadedPlugin{ID: id, Name: "p", GRPCClient: c, IsHealthy: true, SupersededByBuiltin: c == rateLimiter}
	}
	pm.service = chainService{plugins: data}

	got, err := pm.GetPluginsForLLM(1, interfaces.HookTypePostAuth)
	require.NoError(t, err)
	var ids []uint
	for _, p := range got {
		ids = append(ids, p.ID)
	}
	assert.Equal(t, []uint{1, 3}, ids)

	in := &interfaces.EnrichedRequest{PluginRequest: &interfaces.PluginRequest{Headers: map[string]string{}}}
	_, err = pm.ExecutePluginChain(1, interfaces.HookTypePostAuth, in, &interfaces.PluginContext{})
	require.NoError(t, err)
	assert.Equal(t, 1, first.postAuth)
	assert.Equal(t, 0, rateLimiter.postAuth, "the Rate Limiter plugin's hook is skipped")
	assert.Equal(t, 1, last.postAuth)
	assert.Contains(t, pm.loadedPlugins, uint(2), "the plugin stays loaded")
}
