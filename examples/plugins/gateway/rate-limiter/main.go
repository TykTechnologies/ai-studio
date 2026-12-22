// Command rate-limiter is an example plugin: request and concurrency limits
// for an LLM's requests, counted in memory, in a post_auth hook with the
// response hooks giving concurrent slots back.
//
// It is a trimmed copy of the Rate Limiter plugin (com.tyk.rate-limiter),
// kept as a reference for writing a plugin that limits requests. It is not
// the supported way to rate limit: Microgateways from AI Studio 2.4 have rate
// limiting built in (rules in the LLM Editor's Rate limits drawer, storage
// under Settings > Rate limiting), and the built-in limiter gives slots back
// on every exit, which a plugin cannot (see README.md).
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/plugin_sdk"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

//go:embed manifest.json
var manifestBytes []byte

const (
	pluginName    = "rate-limiter-example"
	pluginVersion = "1.0.0"

	// heldMaxAge is how long a request may hold its concurrent slots
	// without its response hooks running (a later plugin or a filter
	// answered it, or the stream ended early): they are then given back.
	heldMaxAge = 10 * time.Minute

	// sweepInterval is how often HandlePostAuth looks for such requests.
	sweepInterval = time.Minute
)

// config is the plugin config: the rules, applied to every LLM the plugin
// is attached to (requests and concurrent rules only in this example).
type config struct {
	FailOpen bool             `json:"fail_open"`
	Rules    []ratelimit.Rule `json:"rules"`
}

// held is an allowed request waiting for its response hooks.
type held struct {
	res     *ratelimit.Result
	started time.Time
}

// RateLimiterPlugin limits requests per its rules.
type RateLimiterPlugin struct {
	plugin_sdk.BasePlugin
	store *ratelimit.MemoryStore
	lim   *ratelimit.Limiter
	rules []ratelimit.Rule

	mu        sync.Mutex
	held      map[string]held // by request id
	lastSweep time.Time
}

// Initialize reads the rules from the plugin config ("config" holds its
// JSON) and starts an in-memory counter store.
func (p *RateLimiterPlugin) Initialize(_ plugin_sdk.Context, cfg map[string]string) error {
	c := config{FailOpen: true}
	if raw := cfg["config"]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return fmt.Errorf("parse config: %w", err)
		}
	}
	for i, r := range c.Rules {
		if r.LimitType == ratelimit.LimitTokens {
			return fmt.Errorf("rule %d (%q): token rules are not part of this example", i+1, r.Name)
		}
		// HandlePostAuth does not set these, so such a rule would never apply.
		for _, dim := range []string{ratelimit.DimIdentityUserID, ratelimit.DimAgentType} {
			if _, match := r.Match[dim]; match || slices.Contains(r.Dimensions, dim) {
				return fmt.Errorf("rule %d (%q): %s rules are not part of this example", i+1, r.Name, dim)
			}
		}
	}
	if err := ratelimit.ValidateRules(c.Rules); err != nil {
		return err
	}
	if p.store != nil {
		_ = p.store.Close()
	}
	p.store = ratelimit.NewMemoryStore()
	p.lim = ratelimit.New(p.store, c.FailOpen)
	p.rules = c.Rules
	p.held = map[string]held{}
	log.Printf("%s: %d rules (counted in memory, per gateway)", pluginName, len(c.Rules))
	return nil
}

// Shutdown closes the counter store.
func (p *RateLimiterPlugin) Shutdown(plugin_sdk.Context) error {
	if p.store != nil {
		return p.store.Close()
	}
	return nil
}

// GetManifest returns the plugin manifest.
func (p *RateLimiterPlugin) GetManifest() ([]byte, error) { return manifestBytes, nil }

// HandlePostAuth checks the rules. A refused request gets a 429 with
// Retry-After and the X-RateLimit-* headers; an allowed one is held until
// its response, which gives its concurrent slots back.
func (p *RateLimiterPlugin) HandlePostAuth(_ plugin_sdk.Context, req *pb.EnrichedRequest) (*pb.PluginResponse, error) {
	pc := req.GetRequest().GetContext()
	if pc == nil || len(p.rules) == 0 {
		return &pb.PluginResponse{}, nil
	}
	p.releaseStale(time.Now())

	r := ratelimit.Request{
		AppID:         uint(pc.GetAppId()),
		UserID:        uint(pc.GetUserId()),
		APIKeyID:      req.GetAuthClaims()["api_key_id"],
		Authorization: req.GetRequest().GetHeaders()["Authorization"],
		LLMSlug:       pc.GetLlmSlug(),
		Model:         requestModel(pc, req.GetRequest()),
	}
	res := p.lim.Evaluate(context.Background(), p.rules, r)
	switch res.Decision {
	case ratelimit.Refuse:
		body, _ := json.Marshal(map[string]string{"error": "Rate limit exceeded: " + res.RefusedBy.RuleName})
		headers := map[string]string{"Content-Type": "application/json"}
		for k, v := range res.Headers {
			headers[k] = v
		}
		return &pb.PluginResponse{Block: true, StatusCode: 429, Headers: headers, Body: body}, nil
	case ratelimit.StorageUnavailable:
		return &pb.PluginResponse{Block: true, StatusCode: 503, Body: []byte(ratelimit.StorageUnavailableBody),
			Headers: map[string]string{"Content-Type": "application/json"}}, nil
	}
	p.mu.Lock()
	p.held[pc.GetRequestId()] = held{res: res, started: time.Now()}
	p.mu.Unlock()
	// Headers returned here would go to the vendor: the client's are set in
	// OnBeforeWriteHeaders.
	return &pb.PluginResponse{}, nil
}

// OnBeforeWriteHeaders adds the request's X-RateLimit-* headers to its
// response, buffered or streamed.
func (p *RateLimiterPlugin) OnBeforeWriteHeaders(_ plugin_sdk.Context, req *pb.HeadersRequest) (*pb.HeadersResponse, error) {
	p.mu.Lock()
	h, ok := p.held[req.GetContext().GetRequestId()]
	p.mu.Unlock()
	if !ok || len(h.res.Headers) == 0 {
		return &pb.HeadersResponse{Headers: req.GetHeaders()}, nil
	}
	out := make(map[string]string, len(req.GetHeaders())+len(h.res.Headers))
	for k, v := range req.GetHeaders() {
		out[k] = v
	}
	for k, v := range h.res.Headers {
		out[k] = v
	}
	return &pb.HeadersResponse{Modified: true, Headers: out}, nil
}

// OnBeforeWrite gives a buffered response's concurrent slots back.
func (p *RateLimiterPlugin) OnBeforeWrite(_ plugin_sdk.Context, req *pb.ResponseWriteRequest) (*pb.ResponseWriteResponse, error) {
	if !req.GetIsStreamChunk() {
		p.release(req.GetContext().GetRequestId())
	}
	return &pb.ResponseWriteResponse{Body: req.GetBody(), Headers: req.GetHeaders()}, nil
}

// OnStreamComplete gives a stream's concurrent slots back.
func (p *RateLimiterPlugin) OnStreamComplete(_ plugin_sdk.Context, req *pb.StreamCompleteRequest) (*pb.StreamCompleteResponse, error) {
	p.release(req.GetContext().GetRequestId())
	return &pb.StreamCompleteResponse{}, nil
}

// requestModel is the model the request names: AI Studio 2.3 and later put
// it in the context metadata; for older hosts it is read from the request.
func requestModel(pc *pb.PluginContext, r *pb.PluginRequest) string {
	if m := pc.GetMetadata()["model"]; m != "" {
		return m
	}
	return plugin_sdk.RequestModel(pc.GetVendor(), r.GetPath(), r.GetBody())
}

func (p *RateLimiterPlugin) release(requestID string) {
	p.mu.Lock()
	h, ok := p.held[requestID]
	delete(p.held, requestID)
	p.mu.Unlock()
	if ok {
		h.res.Release()
	}
}

// releaseStale gives back the slots of requests whose response hooks never
// ran (a request answered before the upstream runs none), at most once per
// sweepInterval.
func (p *RateLimiterPlugin) releaseStale(now time.Time) {
	var stale []held
	p.mu.Lock()
	if now.Sub(p.lastSweep) < sweepInterval {
		p.mu.Unlock()
		return
	}
	p.lastSweep = now
	for id, h := range p.held {
		if now.Sub(h.started) > heldMaxAge {
			stale = append(stale, h)
			delete(p.held, id)
		}
	}
	p.mu.Unlock()
	for _, h := range stale {
		h.res.Release()
	}
}

func main() {
	plugin_sdk.Serve(&RateLimiterPlugin{
		BasePlugin: plugin_sdk.NewBasePlugin(pluginName, pluginVersion, "Example: request and concurrency limits in memory"),
	})
}
