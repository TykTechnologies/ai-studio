package main

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/plugin_sdk"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

func newTestPlugin(t *testing.T, cfg string) *RateLimiterPlugin {
	t.Helper()
	p := &RateLimiterPlugin{}
	if err := p.Initialize(plugin_sdk.Context{}, map[string]string{"config": cfg}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Shutdown(plugin_sdk.Context{}) })
	return p
}

func request(id string) *pb.EnrichedRequest {
	return &pb.EnrichedRequest{Request: &pb.PluginRequest{Context: &pb.PluginContext{RequestId: id, AppId: 1, LlmSlug: "gpt"}}}
}

// One concurrent slot: the second request in flight is refused, and the
// response of the first gives the slot back.
func TestConcurrentSlotHeldUntilTheResponse(t *testing.T) {
	p := newTestPlugin(t, `{"rules":[{"name":"one","enabled":true,"limit_type":"concurrent","limit_value":1,"dimensions":["app_id"],"counter_group":"one"}]}`)
	ctx := plugin_sdk.Context{}
	if r, _ := p.HandlePostAuth(ctx, request("a")); r.Block {
		t.Fatal("first request refused")
	}
	r, _ := p.HandlePostAuth(ctx, request("b"))
	if !r.Block || r.StatusCode != 429 || r.Headers["Retry-After"] == "" {
		t.Fatalf("second request: %+v", r)
	}
	h, _ := p.OnBeforeWriteHeaders(ctx, &pb.HeadersRequest{Context: &pb.PluginContext{RequestId: "a"}, Headers: map[string]string{}})
	if h.Headers["X-RateLimit-Remaining"] != "0" {
		t.Errorf("client headers %v", h.Headers)
	}
	_, _ = p.OnBeforeWrite(ctx, &pb.ResponseWriteRequest{Context: &pb.PluginContext{RequestId: "a"}})
	if r, _ := p.HandlePostAuth(ctx, request("c")); r.Block {
		t.Error("the slot was not given back by the response")
	}
}

func TestRequestsRule(t *testing.T) {
	p := newTestPlugin(t, `{"rules":[{"name":"rpm","enabled":true,"limit_type":"requests","limit_value":2,"window_seconds":60,"dimensions":["app_id"],"counter_group":"rpm"}]}`)
	ctx := plugin_sdk.Context{}
	for i, want := range []bool{false, false, true} {
		if r, _ := p.HandlePostAuth(ctx, request("r")); r.Block != want {
			t.Errorf("request %d: block=%v", i+1, r.Block)
		}
	}
}

func TestTokenRulesAreRefused(t *testing.T) {
	p := &RateLimiterPlugin{}
	err := p.Initialize(plugin_sdk.Context{}, map[string]string{"config": `{"rules":[{"name":"tpm","enabled":true,"limit_type":"tokens","limit_value":5,"window_seconds":60,"dimensions":["global"],"counter_group":"t"}]}`})
	if err == nil {
		t.Error("a token rule must be refused")
	}
}
