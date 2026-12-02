//go:build vendorlive

// Token rules of the built-in rate limiter (TAS-50, features/RateLimiting.md)
// against real vendors: for every vendor and every endpoint that reaches it
// (/llm/call, /ai/, /v1, a Model Router and, for Bedrock, /anthropic/),
// buffered and streamed, the tokens a token rule counts for a response must
// equal what the Rate Limiter plugin counted for the same response
// (requestformat.ParseUsage: the vendor's total, never less than input plus
// output), X-RateLimit-Tokens-Used on a buffered response must agree, and so
// must the analytics record. Once the window's tokens reach a rule's limit,
// the next request on each endpoint is refused with 429.
//
// The count is read from the gateway: a token rule's X-RateLimit-Remaining
// is the limit less the tokens counted so far, so the drop between one
// response and the next is what the first one counted.
//
//	make test-vendors-ratelimit
package vendorconformance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestformat"
	vc "github.com/TykTechnologies/midsommar/v2/pkg/testinfra/vendorconformance"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/require"
)

const (
	// rlMeasureLimit is the measuring rule's limit: never reached.
	rlMeasureLimit = 1_000_000_000
	// rlWindow is the rules' window. Counts are exact within one bucket; a
	// case whose next response falls in the next bucket is not compared.
	rlWindow = 3600
	// rlRefusedToken is the second App's token. Its rule allows one token, so
	// its first request passes and every later one is refused.
	rlRefusedToken = "vendor-conformance-ratelimit-token"
	// rlSettle is how long the tokens of a finished response take to be
	// counted (they are added asynchronously, after the response).
	rlSettle = 2 * time.Second
	rlPrompt = "Reply with one short sentence about rivers."
)

// rlPace is the least time between two calls to a vendor whose quota is
// counted per minute: Google AI's free tier allows 5 requests a minute.
var rlPace = map[models.Vendor]time.Duration{models.GOOGLEAI: 13 * time.Second}

// rateLimitedRoute is a vendor's rate-limited route and Model Router.
type rateLimitedRoute struct {
	vendor     vc.VendorConfig // a copy keyed "<key>-rl": Slug() is the route
	llm        *mgwdb.LLM
	model      string
	routerSlug string
}

// seedRateLimited seeds, for each vendor, a route carrying two token rules
// and a Model Router whose one pool sends every model to it. The measuring
// rule (the conformance App) never refuses; the refusing rule (a second App)
// allows one token. Model Routers are loaded again so the new ones count.
func seedRateLimited(db *gorm.DB, container *services.ServiceContainer, vendors []vc.VendorConfig, appID uint, maxTokens int) (map[string]*rateLimitedRoute, error) {
	refused := &mgwdb.App{Name: "Vendor Conformance (rate limited)", IsActive: true}
	if err := db.Create(refused).Error; err != nil {
		return nil, err
	}
	if err := db.Create(&mgwdb.APIToken{Token: rlRefusedToken, Name: "vendor-conformance-ratelimit", AppID: refused.ID, IsActive: true}).Error; err != nil {
		return nil, err
	}

	out := make(map[string]*rateLimitedRoute, len(vendors))
	for _, v := range vendors {
		rv := v
		rv.Key = v.Key + "-rl"
		rv.Models = map[vc.ModelSlot]string{}
		for slot, m := range v.Models {
			rv.Models[slot] = m
		}
		// /anthropic/ always calls the route's default model.
		if bridge := v.Extra["anthropic_bridge_model"]; v.Vendor == models.BEDROCK && bridge != "" {
			rv.Models[vc.ModelLatest] = bridge
		}
		llm, err := seedLLM(db, container, rv, maxTokens)
		if err != nil {
			return nil, err
		}
		rules := []ratelimit.Rule{
			{
				Name: "measure", Enabled: true, Action: ratelimit.ActionEnforce, LimitType: ratelimit.LimitTokens,
				LimitValue: rlMeasureLimit, WindowSeconds: rlWindow, Dimensions: []string{ratelimit.DimAppID},
				Match: map[string]string{ratelimit.DimAppID: strconv.FormatUint(uint64(appID), 10)}, CounterGroup: "vt-measure-" + rv.Key,
			},
			{
				Name: "one-token", Enabled: true, Action: ratelimit.ActionEnforce, LimitType: ratelimit.LimitTokens,
				LimitValue: 1, WindowSeconds: rlWindow, Dimensions: []string{ratelimit.DimAppID},
				Match: map[string]string{ratelimit.DimAppID: strconv.FormatUint(uint64(refused.ID), 10)}, CounterGroup: "vt-refuse-" + rv.Key,
				Position: 1,
			},
		}
		raw, err := json.Marshal(rules)
		if err != nil {
			return nil, err
		}
		if err := db.Model(llm).Update("rate_limit_rules", mgwdb.JSON(raw)).Error; err != nil {
			return nil, err
		}

		router := &mgwdb.ModelRouter{Name: "VT " + rv.Key, Slug: rv.Slug() + "r", APICompat: "openai", IsActive: true}
		if err := db.Create(router).Error; err != nil {
			return nil, err
		}
		pool := &mgwdb.ModelPool{RouterID: router.ID, Name: "all", ModelPattern: "*", SelectionAlgorithm: "round_robin"}
		if err := db.Create(pool).Error; err != nil {
			return nil, err
		}
		if err := db.Create(&mgwdb.PoolVendor{PoolID: pool.ID, LLMID: llm.ID, LLMSlug: llm.Slug, Weight: 1, IsActive: true}).Error; err != nil {
			return nil, err
		}
		for _, a := range []uint{appID, refused.ID} {
			if err := db.Create(&mgwdb.AppLLM{AppID: a, LLMID: llm.ID, IsActive: true}).Error; err != nil {
				return nil, err
			}
			if err := db.Create(&mgwdb.AppModelRouter{AppID: a, ModelRouterID: router.ID}).Error; err != nil {
				return nil, err
			}
		}
		model, _ := rv.Model(vc.ModelLatest)
		out[v.Key] = &rateLimitedRoute{vendor: rv, llm: llm, model: model, routerSlug: router.Slug}
	}
	if container.ModelRouterService != nil {
		if err := container.ModelRouterService.LoadRouters(""); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// rlEndpoint is one way of reaching a vendor through the gateway.
type rlEndpoint struct {
	name   string
	stream bool
	// wire is the vendor whose usage shape the client receives, for
	// requestformat.ParseUsage.
	wire string
	// native is true when the client receives the vendor's own response,
	// the body the plugin read; elsewhere the gateway translated it.
	native bool
	url    string
	body   []byte
	hdr    map[string]string
	// skip, when set, is why this vendor has no such endpoint.
	skip string
	// fallback is the body to send instead when the model refuses the
	// request as a capability it lacks (the vendor's previous model).
	fallback []byte
}

// rlEndpoints lists the endpoints of a rate-limited route, buffered and
// streamed. tools adds a tool-calling request on /ai/ (tool definitions
// count as prompt tokens).
func (h *harness) rlEndpoints(r *rateLimitedRoute, maxTokens int) []rlEndpoint {
	v := r.vendor
	var eps []rlEndpoint
	for _, stream := range []bool{false, true} {
		mode := "buffered"
		if stream {
			mode = "streamed"
		}
		eps = append(eps, h.rlNative(r, stream, maxTokens, mode))

		oai := func(model string) []byte {
			req := vc.ChatRequest{"model": model, "max_tokens": maxTokens, "messages": []any{map[string]any{"role": "user", "content": rlPrompt}}}
			if stream {
				req["stream"] = true
				req["stream_options"] = map[string]any{"include_usage": true}
			}
			return req.JSON()
		}
		eps = append(eps,
			rlEndpoint{name: "ai/" + mode, stream: stream, wire: "openai", url: h.URLFor(vc.SurfaceShim, v), body: oai(r.model)},
			rlEndpoint{name: "v1/" + mode, stream: stream, wire: "openai", url: h.URLFor(vc.SurfaceUniversal, v), body: oai(h.ModelString(vc.SurfaceUniversal, v, r.model))},
			rlEndpoint{name: "router/" + mode, stream: stream, wire: "openai", url: fmt.Sprintf("%s/ai/%s/v1/chat/completions", h.baseURL, r.routerSlug), body: oai(r.model)},
		)

		anth := rlEndpoint{name: "anthropic/" + mode, stream: stream, wire: "anthropic",
			url: fmt.Sprintf("%s/anthropic/%s/v1/messages", h.baseURL, v.Slug()),
			hdr: map[string]string{"anthropic-version": "2023-06-01"}}
		// The bridge calls the route's default model: the Anthropic bridge
		// model when VT_BEDROCK_ANTHROPIC_MODEL is set, else the Bedrock
		// model under test (Converse serves both).
		switch {
		case v.Vendor != models.BEDROCK:
			anth.skip = "the /anthropic/ bridge serves Bedrock LLMs only"
		default:
			body := map[string]any{"model": r.model, "max_tokens": maxTokens, "messages": []any{map[string]any{"role": "user", "content": rlPrompt}}}
			if stream {
				body["stream"] = true
			}
			anth.body, _ = json.Marshal(body)
		}
		eps = append(eps, anth)
	}

	// A tool-calling request: the tool definition is prompt tokens.
	toolReq, _ := vc.BuildRequest(vc.Case{Vendor: v, Surface: vc.SurfaceShim, Scenario: vc.ScenarioTools, Model: r.model}, h.cfg)
	tools := rlEndpoint{name: "ai/tools/buffered", wire: "openai", url: h.URLFor(vc.SurfaceShim, v), body: toolReq.WithModel(r.model).JSON()}
	if prev, ok := v.Model(vc.ModelPrev); ok {
		tools.fallback = toolReq.WithModel(prev).JSON()
	}
	eps = append(eps, tools)
	return eps
}

// rlNative is the /llm/call/ endpoint with the vendor's own request body.
func (h *harness) rlNative(r *rateLimitedRoute, stream bool, maxTokens int, mode string) rlEndpoint {
	v := r.vendor
	ep := rlEndpoint{name: "llm/" + mode, stream: stream, native: true, wire: string(v.Vendor), url: h.URLFor(vc.SurfaceSDK, v), hdr: vendorHeaders(vc.SurfaceSDK, v)}
	user := []any{map[string]any{"role": "user", "content": rlPrompt}}
	var body map[string]any
	switch v.Vendor {
	case models.OPENAI:
		body = map[string]any{"model": r.model, "max_completion_tokens": maxTokens, "messages": user}
		if stream {
			// Without it, OpenAI streams report no usage (documented).
			body["stream"], body["stream_options"] = true, map[string]any{"include_usage": true}
		}
	case models.ANTHROPIC:
		body = map[string]any{"model": r.model, "max_tokens": maxTokens, "messages": user}
		if stream {
			body["stream"] = true
		}
	case models.GOOGLEAI, models.VERTEX:
		ep.url = strings.ReplaceAll(ep.url, "{model}", r.model)
		if stream {
			ep.url = strings.Replace(ep.url, ":generateContent", ":streamGenerateContent?alt=sse", 1)
		}
		body = map[string]any{
			"contents":         []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": rlPrompt}}}},
			"generationConfig": map[string]any{"maxOutputTokens": maxTokens},
		}
	case models.BEDROCK:
		op := "converse"
		if stream {
			op = "converse-stream"
		}
		ep.url = fmt.Sprintf("%s/llm/call/%s/model/%s/%s", h.baseURL, v.Slug(), r.model, op)
		body = map[string]any{
			"messages":        []any{map[string]any{"role": "user", "content": []any{map[string]any{"text": rlPrompt}}}},
			"inferenceConfig": map[string]any{"maxTokens": maxTokens},
		}
	default:
		ep.skip = "no native request shape for vendor " + string(v.Vendor)
		return ep
	}
	ep.body, _ = json.Marshal(body)
	return ep
}

// rlResponse is one gateway response, read whole (a stream too).
type rlResponse struct {
	status int
	header http.Header
	body   []byte
	bucket int64 // the rules' window bucket the response arrived in
}

// rlPost sends a request with token. A refusal by the rate limiter (it
// carries X-RateLimit-Limit) is the result; an upstream's own 429, 503 or 529
// is waited out a few times, as the harness does, since it says nothing about
// the rate limiter. A model that refuses the request as a capability it
// lacks gets ep.fallback instead, when there is one.
func (h *harness) rlPost(t *testing.T, ep rlEndpoint, token string) rlResponse {
	t.Helper()
	body := ep.body
	for attempt := 0; ; attempt++ {
		r := h.rlPostOnce(t, ep, body, token)
		if _, gap := modelCapabilityGap(r.body); gap && r.status == http.StatusBadRequest && ep.fallback != nil && !bytes.Equal(body, ep.fallback) {
			body = ep.fallback
			continue
		}
		busy := r.status == http.StatusTooManyRequests || r.status == http.StatusServiceUnavailable || r.status == 529
		if !busy || r.header.Get(ratelimit.HeaderLimit) != "" || attempt >= maxRateLimitRetries {
			return r
		}
		wait := 20 * time.Second
		if limited, w := isRateLimited(r.status, r.body); limited {
			wait = w // the vendor's "retry in Ns", when it names one
		}
		time.Sleep(wait)
	}
}

func (h *harness) rlPostOnce(t *testing.T, ep rlEndpoint, body []byte, token string) rlResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), h.cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.url, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if ep.stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	for k, v := range ep.hdr {
		req.Header.Set(k, v)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	release := h.acquire()
	defer release()
	resp, err := h.client.Do(req)
	require.NoError(t, err, "POST %s", ep.url)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return rlResponse{status: resp.StatusCode, header: resp.Header, body: data, bucket: time.Now().Unix() / rlWindow}
}

// remaining is a response's X-RateLimit-Remaining.
func (r rlResponse) remaining(t *testing.T) int {
	t.Helper()
	v := r.header.Get(ratelimit.HeaderRemaining)
	n, err := strconv.Atoi(v)
	require.NoError(t, err, "X-RateLimit-Remaining %q (status %d): %s", v, r.status, bodyExcerpt(r.body))
	return n
}

// rlRow is one measured case, for the run's summary.
type rlRow struct {
	vendor, endpoint                   string
	status                             int
	counted, parsed, header, analytics int
	note                               string
}

// TestRateLimitTokenRules checks token rules on every vendor x endpoint x
// buffered/streamed combination.
func TestRateLimitTokenRules(t *testing.T) {
	h := setup(t)
	if len(h.rateLimited) == 0 {
		t.Skip("no vendor has credentials")
	}
	var rows []rlRow
	t.Cleanup(func() { logRLSummary(t, rows) })

	for _, v := range h.cfg.Vendors {
		r := h.rateLimited[v.Key]
		if r == nil {
			continue
		}
		t.Run(v.Key, func(t *testing.T) {
			eps := h.rlEndpoints(r, h.cfg.MaxTokens)
			var runnable []rlEndpoint
			for _, ep := range eps {
				if ep.skip != "" {
					rows = append(rows, rlRow{vendor: v.Key, endpoint: ep.name, note: "unsupported: " + ep.skip})
					continue
				}
				runnable = append(runnable, ep)
			}

			// Each response's Remaining is the limit less what was counted
			// before it; the next one shows what it added.
			resps := make([]rlResponse, len(runnable))
			lastEvent := latestEventID(t, h.db)
			events := make([]int, len(runnable))
			for i, ep := range runnable {
				resps[i] = h.rlPost(t, ep, testAPIToken)
				time.Sleep(max(rlSettle, rlPace[v.Vendor]))
				events[i], lastEvent = analyticsTokensSince(t, h.db, r.llm.ID, lastEvent)
			}
			// One more request reads the last case's count.
			time.Sleep(rlPace[v.Vendor])
			closing := h.rlPost(t, runnable[0], testAPIToken)

			for i, ep := range runnable {
				resp, next := resps[i], closing
				if i+1 < len(resps) {
					next = resps[i+1]
				}
				row := rlRow{vendor: v.Key, endpoint: ep.name, status: resp.status, analytics: events[i]}
				t.Run(strings.ReplaceAll(ep.name, "/", "-"), func(t *testing.T) {
					if resp.status != http.StatusOK {
						row.note = "upstream: " + bodyExcerpt(resp.body)
						t.Errorf("status %d: %s", resp.status, bodyExcerpt(resp.body))
						return
					}
					row.parsed = requestformat.ParseUsage(ep.wire, resp.body).TotalTokens
					row.counted = resp.remaining(t) - next.remaining(t)
					if hv := resp.header.Get(ratelimit.HeaderTokensUsed); hv != "" {
						row.header, _ = strconv.Atoi(hv)
					}
					// Once the window has moved on, the previous bucket's weight
					// shrinks between any two responses, so no later pair is
					// exact either.
					if resp.bucket != resps[0].bucket || next.bucket != resps[0].bucket {
						row.note = "window bucket changed during the run; not compared"
						t.Skip(row.note)
					}
					if row.analytics != row.counted {
						t.Errorf("analytics recorded %d tokens, counted %d", row.analytics, row.counted)
					}
					switch {
					case row.counted == row.parsed:
					case ep.native:
						t.Errorf("counted %d tokens; the plugin's ParseUsage of the response gives %d", row.counted, row.parsed)
					case v.Vendor == models.GOOGLEAI || v.Vendor == models.VERTEX:
						// The count is the native response's total, as the
						// plugin counted it on the inner hop; the translated
						// usage leaves out thinking (midsommar-clean-a2i).
						row.note = "translated usage omits thinking (midsommar-clean-a2i)"
					default:
						t.Errorf("counted %d tokens; the usage the client received gives %d", row.counted, row.parsed)
					}
					if !ep.stream && row.header != row.counted {
						t.Errorf("X-RateLimit-Tokens-Used %d, counted %d (midsommar-clean-46hb.44)", row.header, row.counted)
					}
					if ep.stream && row.header != 0 {
						t.Errorf("X-RateLimit-Tokens-Used %d on a stream (sent before the tokens are known)", row.header)
					}
					if row.counted <= 0 {
						t.Errorf("no tokens counted")
					}
				})
				rows = append(rows, row)
			}

			// Refusals: the second App's first request passes (nothing
			// counted yet) and its tokens exceed the one-token rule, so the
			// next request on every endpoint is refused before the vendor.
			time.Sleep(rlPace[v.Vendor])
			first := h.rlPost(t, runnable[0], rlRefusedToken)
			require.Equal(t, http.StatusOK, first.status, "first request of the one-token App: %s", bodyExcerpt(first.body))
			time.Sleep(rlSettle)
			for _, ep := range runnable {
				t.Run("refused-"+strings.ReplaceAll(ep.name, "/", "-"), func(t *testing.T) {
					resp := h.rlPost(t, ep, rlRefusedToken)
					if resp.status != http.StatusTooManyRequests {
						t.Fatalf("status %d, want 429: %s", resp.status, bodyExcerpt(resp.body))
					}
					for _, name := range []string{ratelimit.HeaderLimit, ratelimit.HeaderReset, ratelimit.HeaderRetryAfter} {
						if resp.header.Get(name) == "" {
							t.Errorf("429 without %s", name)
						}
					}
					if got := resp.header.Get(ratelimit.HeaderRemaining); got != "0" {
						t.Errorf("X-RateLimit-Remaining %q on a 429", got)
					}
				})
			}
		})
	}
}

// latestEventID is the newest analytics event id (0 for none).
func latestEventID(t *testing.T, db *gorm.DB) uint {
	t.Helper()
	var id uint
	require.NoError(t, db.Model(&mgwdb.AnalyticsEvent{}).Select("COALESCE(MAX(id), 0)").Scan(&id).Error)
	return id
}

// analyticsTokensSince sums the tokens the analytics events of an LLM
// recorded after event id after (input plus output, as counted), and
// returns the newest id.
func analyticsTokensSince(t *testing.T, db *gorm.DB, llmID, after uint) (int, uint) {
	t.Helper()
	var evs []mgwdb.AnalyticsEvent
	require.NoError(t, db.Where("id > ? AND llm_id = ?", after, llmID).Order("id").Find(&evs).Error)
	total := 0
	for _, e := range evs {
		total += max(e.TotalTokens, e.PromptTokens+e.ResponseTokens)
		after = e.ID
	}
	return total, latestEventIDAtLeast(t, db, after)
}

func latestEventIDAtLeast(t *testing.T, db *gorm.DB, id uint) uint {
	if latest := latestEventID(t, db); latest > id {
		return latest
	}
	return id
}

// logRLSummary prints the run as a table, for the bead notes.
func logRLSummary(t *testing.T, rows []rlRow) {
	var b strings.Builder
	fmt.Fprintf(&b, "\n%-14s %-20s %6s %8s %8s %8s %9s  %s\n", "vendor", "endpoint", "status", "counted", "parsed", "header", "analytics", "note")
	for _, r := range rows {
		fmt.Fprintf(&b, "%-14s %-20s %6d %8d %8d %8d %9d  %s\n", r.vendor, r.endpoint, r.status, r.counted, r.parsed, r.header, r.analytics, r.note)
	}
	t.Log(b.String())
}
