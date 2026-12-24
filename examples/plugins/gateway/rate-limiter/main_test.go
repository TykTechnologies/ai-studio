package main

import (
	"strings"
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

// A rule for one model applies to requests for that model only: from the
// context metadata, or from the request body on hosts that do not set it.
func TestModelsFilter(t *testing.T) {
	p := newTestPlugin(t, `{"rules":[{"name":"gpt4o","enabled":true,"limit_type":"requests","limit_value":1,"window_seconds":60,"models":["gpt-4o"],"dimensions":["model"],"counter_group":"m"}]}`)
	ctx := plugin_sdk.Context{}
	withModel := func(id, model string, inMetadata bool) *pb.EnrichedRequest {
		r := request(id)
		r.Request.Context.Vendor = "openai"
		r.Request.Path = "/llm/rest/gpt/v1/chat/completions"
		if inMetadata {
			r.Request.Context.Metadata = map[string]string{"model": model}
		} else {
			r.Request.Body = []byte(`{"model":"` + model + `","messages":[]}`)
		}
		return r
	}
	if r, _ := p.HandlePostAuth(ctx, withModel("1", "gpt-4o", true)); r.Block {
		t.Fatal("first gpt-4o request refused")
	}
	if r, _ := p.HandlePostAuth(ctx, withModel("2", "gpt-4o", false)); !r.Block {
		t.Error("second gpt-4o request (model from the body) allowed")
	}
	if r, _ := p.HandlePostAuth(ctx, withModel("3", "gpt-4o-mini", true)); r.Block {
		t.Error("the rule applied to another model")
	}
}

// Stale holds are swept at most once per interval.
func TestReleaseStaleIsThrottled(t *testing.T) {
	p := newTestPlugin(t, `{"rules":[{"name":"one","enabled":true,"limit_type":"concurrent","limit_value":1,"dimensions":["app_id"],"counter_group":"one"}]}`)
	ctx := plugin_sdk.Context{}
	if r, _ := p.HandlePostAuth(ctx, request("a")); r.Block {
		t.Fatal("first request refused")
	}
	p.mu.Lock()
	h := p.held["a"]
	h.started = h.started.Add(-2 * heldMaxAge)
	p.held["a"] = h
	p.mu.Unlock()
	// Swept just now (the first request's call): the stale hold stays
	if r, _ := p.HandlePostAuth(ctx, request("b")); !r.Block {
		t.Fatal("swept again within the interval")
	}
	p.mu.Lock()
	p.lastSweep = p.lastSweep.Add(-2 * sweepInterval)
	p.mu.Unlock()
	if r, _ := p.HandlePostAuth(ctx, request("c")); r.Block {
		t.Error("the stale slot was not given back once the interval passed")
	}
}

func TestTokenRulesAreRefused(t *testing.T) {
	p := &RateLimiterPlugin{}
	err := p.Initialize(plugin_sdk.Context{}, map[string]string{"config": `{"rules":[{"name":"tpm","enabled":true,"limit_type":"tokens","limit_value":5,"window_seconds":60,"dimensions":["global"],"counter_group":"t"}]}`})
	if err == nil {
		t.Error("a token rule must be refused")
	}
}

// Rules this example cannot enforce are refused, not loaded and skipped.
func TestInitializeRefusesRulesItDoesNotEnforce(t *testing.T) {
	for what, fields := range map[string]string{
		"token rules":            `"limit_type":"tokens","window_seconds":60,"dimensions":["app_id"]`,
		"identity_user_id rules": `"limit_type":"concurrent","dimensions":["app_id","identity_user_id"]`,
		"agent_type rules":       `"limit_type":"concurrent","match":{"agent_type":"codex"}`,
	} {
		p := &RateLimiterPlugin{}
		err := p.Initialize(plugin_sdk.Context{}, map[string]string{
			"config": `{"rules":[{"name":"r","enabled":true,"limit_value":1,"counter_group":"r",` + fields + `}]}`})
		if err == nil || !strings.Contains(err.Error(), what+" are not part of this example") {
			t.Errorf("%s: %v", what, err)
		}
	}
}
