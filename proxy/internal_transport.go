package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/rs/zerolog/log"
)

// InternalRoutingTransport intercepts SDK HTTP calls for internal routing.
// When the /ai/ (OpenAI compatibility) endpoint routes requests through /llm/,
// this transport:
// 1. Strips vendor-specific auth headers set by the SDK
// 2. Passes through the original client's Authorization header
//
// This allows /llm/ to authenticate the request using the client's credentials
// and then set the correct vendor auth (from stored LLM config) before forwarding.
type InternalRoutingTransport struct {
	underlying   http.RoundTripper
	originalAuth string // From the /ai/ request's Authorization header
	// extra headers to add to every loopback request; the failover marker
	// rides here so the inner hop can grant inherited access to a fallback.
	extra http.Header
	// thoughtSignatures carries Gemini thought signatures past the Google AI
	// client (gemini_thought_signatures.go), and records the thinking tokens
	// for the request context's geminiThoughts; set for Google AI and Vertex.
	thoughtSignatures bool
	// safetyStops are the vendor's (geminiSafetyStops), with thoughtSignatures.
	safetyStops map[string]bool
}

// NewInternalRoutingTransport creates a transport that passes through the original
// client auth header while stripping any vendor-specific auth headers set by the SDK.
//
// serverTLS must be true when the listener being called back terminates TLS: the
// loopback then dials 127.0.0.1 over HTTPS without verifying the certificate,
// which is issued for the public hostname rather than the loopback address.
//
// This builds a private connection pool; the proxy's request path uses
// newInternalRoutingTransport with a shared pool instead.
func NewInternalRoutingTransport(originalAuth string, serverTLS bool) *InternalRoutingTransport {
	return newInternalRoutingTransport(newLoopbackTransport(serverTLS), originalAuth)
}

// newInternalRoutingTransport wraps an existing pool with the per-request auth
// handling. The wrapper is cheap and holds only the caller's Authorization
// header; the underlying pool is what must be shared across requests.
func newInternalRoutingTransport(underlying http.RoundTripper, originalAuth string) *InternalRoutingTransport {
	return &InternalRoutingTransport{
		underlying:   underlying,
		originalAuth: originalAuth,
	}
}

// newLoopbackTransport builds the connection pool for calls back into our own
// listener on 127.0.0.1.
func newLoopbackTransport(serverTLS bool) *http.Transport {
	// Create a custom transport that disables automatic gzip handling
	// This prevents double-decompression issues when the SDK also tries to handle gzip
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true // Don't add Accept-Encoding or auto-decompress
	// Every /ai/ and unified-router request makes this hop to one host, so
	// the default of 2 idle connections per host churned connections under
	// any concurrency (see upstreamMaxIdleConnsPerHost).
	transport.MaxIdleConns = upstreamMaxIdleConns
	transport.MaxIdleConnsPerHost = upstreamMaxIdleConnsPerHost
	if serverTLS {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // loopback to our own listener on 127.0.0.1
	}
	return transport
}

func (t *InternalRoutingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// DEBUG: Log the outgoing request details. Measuring the body means
	// reading and re-buffering it, so do it only when the line is logged.
	if ev := log.Debug().Ctx(req.Context()); ev.Enabled() {
		bodySize := int64(0)
		if req.Body != nil {
			// Read body to get size, then restore it
			bodyBytes, err := io.ReadAll(req.Body)
			if err == nil {
				bodySize = int64(len(bodyBytes))
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			}
		}
		ev.Str("url", req.URL.String()).
			Str("method", req.Method).
			Int64("body_size", bodySize).
			Int64("content_length", req.ContentLength).
			Msg("InternalRoutingTransport.RoundTrip")
	}

	// Strip SDK-set vendor auth headers
	// The SDK may set these, but /llm/ will set the correct vendor auth
	// from stored LLM credentials via vendor.ProxySetAuthHeader()
	req.Header.Del("x-api-key")     // Anthropic
	req.Header.Del("Authorization") // OpenAI/others (SDK may set this)
	// The Google AI client (Google AI and Vertex LLMs) carries the dummy key
	// as x-goog-api-key or key=; it is never a credential for /llm/.
	req.Header.Del("x-goog-api-key")
	if q := req.URL.Query(); q.Has("key") {
		q.Del("key")
		req.URL.RawQuery = q.Encode()
	}

	// Pass through the original client auth so /llm/ can authenticate
	if t.originalAuth != "" {
		req.Header.Set("Authorization", t.originalAuth)
	}
	for k, v := range t.extra {
		req.Header[k] = v
	}
	// Mark the hop so the inner handler answers a policy block in the
	// OpenAI error envelope the driver on this side can read (see
	// respondPolicyBlock). The marker changes only the error body's shape,
	// never what is enforced, so it needs no trust.
	req.Header.Set(hdrInternalHop, internalHopToken)
	setInternalDeadline(req)
	setLoopbackRequestIDs(req)
	setLoopbackStreamTiming(req)
	ledger, ledgerDone := setLoopbackLedger(req)
	defer ledgerDone()
	end, endDone := setLoopbackStreamEnd(req)
	defer endDone()
	if t.thoughtSignatures {
		if err := withThoughtSignaturesRestored(req); err != nil {
			return nil, err
		}
	}

	resp, err := loopbackRoundTrip(t.underlying, req)
	if relay := loopbackRelayFrom(req.Context()); relay != nil {
		relay.setEnd(end)
		switch {
		case err != nil:
			relay.clearFailure()
		case resp.StatusCode < http.StatusMultipleChoices:
			relay.capture(resp.Header)
			relay.setLedgerHop(ledger)
			relay.clearFailure()
			relay.watchStream(resp)
		case resp.StatusCode >= http.StatusBadRequest:
			relay.captureFailure(resp)
			noteLoopbackRefusal(req.Context(), resp.Header)
		}
	}
	if t.thoughtSignatures && err == nil && resp.StatusCode < http.StatusMultipleChoices && resp.Body != nil {
		resp.Body = newSignatureCarrier(resp.Body, geminiThoughtsFrom(req.Context()), t.safetyStops)
		resp.ContentLength = -1 // the rewrite changes the length
		resp.Header.Del("Content-Length")
	}
	return resp, err
}

// loopbackRelay carries the inner hop's plugin headers back to the /ai/
// handler. The SDK driver consumes the loopback response itself, so without
// it headers a plugin set on /llm/call/ (a cache hit's X-Cache-Status, for
// example) never reach the client of the OpenAI-compatible endpoint.
type loopbackRelay struct {
	// buffered: the client waits for the whole answer, though the driver
	// streams it from the inner hop.
	buffered bool
	// attempt: the client gets the answer as it comes (nil otherwise).
	attempt *streamAttempt

	mu sync.Mutex
	h  http.Header
	// failStatus and failBody are the latest loopback response when it was a
	// refusal. The drivers turn it into an error string that keeps little of
	// it (Google's keeps no message at all), so the outer hop reads the
	// reason from here instead (see attemptFailure.withLoopback).
	failStatus int
	failBody   []byte
	// failHeader is the refusal's relayed headers: a rate limiter's 429
	// carries its X-RateLimit-* retry hint, which the client is owed.
	failHeader http.Header
	// stream is the latest successful loopback response, whose trailer says
	// whether the inner hop blocked its stream (hdrStreamBlocked).
	stream *http.Response
	// broke: reading that response's body failed (streamBroke).
	broke bool
	// ledger is where that response's hop reports its tokens, nil with the
	// context ledger off.
	ledger *ledgerHop
	// end is where the latest loopback request's hop says that its answer
	// was cut off.
	end *hopEnd
}

func (l *loopbackRelay) setEnd(end *hopEnd) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.end = end
}

// timedOut reports that a gateway limit ended the inner hop's vendor call.
// Read it once the driver is done with the response.
func (l *loopbackRelay) timedOut() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.end.get().timedOut()
}

// tooLarge reports that the inner hop ended the vendor's answer because it is
// larger than the gateway can hold. Read it as timedOut.
func (l *loopbackRelay) tooLarge() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.end.get() == streamTooLarge
}

func (l *loopbackRelay) setLedgerHop(hop *ledgerHop) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ledger = hop
}

// ledgerHop is the ledgerHop of the latest successful loopback response.
func (l *loopbackRelay) ledgerHop() *ledgerHop {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ledger
}

// maxDrainOnClose bounds what a driver's early Close reads to reach the
// loopback stream's end (and its trailer). The inner hop ends a blocked
// stream right after its error event.
const maxDrainOnClose = 1 << 20

// watchStream remembers resp for its trailer, and makes a driver that stops
// reading early (on the error event) still read to the end on Close, so the
// trailer arrives.
func (l *loopbackRelay) watchStream(resp *http.Response) {
	resp.Body = &drainOnClose{ReadCloser: resp.Body, failed: func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.broke = l.broke || l.stream == resp
	}}
	l.mu.Lock()
	l.stream, l.broke = resp, false
	l.mu.Unlock()
}

// streamBroke reports whether the latest successful loopback stream broke off
// (abortStream), or ended normally though the vendor's was cut off. The AWS
// SDK reports no error for either.
// Read it once the driver is done with the response.
func (l *loopbackRelay) streamBroke() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.broke || l.end.get().cutOff()
}

// streamBlocked is the block message the inner hop sent in its trailer, or
// "". Read it once the driver is done with the response.
func (l *loopbackRelay) streamBlocked() string {
	return l.streamTrailer(hdrStreamBlocked)
}

// streamTrailer is a trailer of the latest successful loopback stream, or
// "". Read it once the driver is done with the response: the trailer
// arrives after the body.
func (l *loopbackRelay) streamTrailer(key string) string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	resp := l.stream
	l.mu.Unlock()
	if resp == nil {
		return ""
	}
	// A driver may return without reading or closing the body.
	_ = resp.Body.Close()
	return resp.Trailer.Get(key)
}

type drainOnClose struct {
	io.ReadCloser
	// failed is called when a read fails, the driver's or one of Close's to
	// reach the end: either way the stream has no end. A read that fails
	// because the body is closed does not count.
	failed func()
	closed atomic.Bool
}

func (d *drainOnClose) Read(p []byte) (int, error) {
	n, err := d.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && !d.closed.Load() {
		d.failed()
	}
	return n, err
}

func (d *drainOnClose) Close() error {
	_, _ = io.CopyN(io.Discard, d, maxDrainOnClose)
	d.closed.Store(true)
	return d.ReadCloser.Close()
}

// maxRelayedErrorBody caps how much of a refusal's body is kept. The inner
// hop's own errors are a few hundred bytes; a vendor's may be longer, and
// only needs its message.
const maxRelayedErrorBody = 16 << 10

type loopbackRelayKey struct{}

func withLoopbackRelay(ctx context.Context, relay *loopbackRelay) context.Context {
	return context.WithValue(ctx, loopbackRelayKey{}, relay)
}

func loopbackRelayFrom(ctx context.Context) *loopbackRelay {
	relay, _ := ctx.Value(loopbackRelayKey{}).(*loopbackRelay)
	return relay
}

// relayedLoopbackHeaders are the plugin response headers passed on from the
// inner hop to the /ai/ client, each name alone and as a "name-" prefix: the
// cache plugins' X-Cache, the Prompt Compressor's X-Tyk-Compression, the load
// balancer's X-LB (X-LB-Upstream, -Pool, -Latency-Ms) and the rate limiter's
// X-RateLimit (-Limit, -Remaining, -Reset, -Tokens-Used, ...) with the
// Retry-After of its 429, which a vendor may send as well: they describe the
// same caller's quota. Other vendor and
// transport headers describe the loopback response, not the translated one,
// and other X-Tyk- headers are internal (the failover token is a per-process
// secret), so the list stays exact.
var relayedLoopbackHeaders = []string{"X-Cache", "X-Tyk-Compression", "X-LB", "X-RateLimit", "Retry-After"}

// isRelayedLoopbackHeader reports whether an inner-hop response header is
// passed on to the /ai/ client.
func isRelayedLoopbackHeader(key string) bool {
	for _, name := range relayedLoopbackHeaders {
		if strings.EqualFold(key, name) ||
			len(key) > len(name)+1 && strings.EqualFold(key[:len(name)+1], name+"-") {
			return true
		}
	}
	return false
}

// Relayed headers can come from a vendor (or a CDN in front of it) as well as
// a plugin, so how much is copied onto the client response is capped. The
// cache plugin sets at most seven short values, the Prompt Compressor three,
// the load balancer three and the rate limiter six; a vendor's own rate
// limit headers (OpenAI sends six) come on top.
const (
	maxRelayedHeaderValues = 32
	maxRelayedHeaderBytes  = 8 << 10
)

// capture keeps the relayed headers of the latest successful loopback
// response. A driver that retries replaces the earlier response's headers.
func (l *loopbackRelay) capture(h http.Header) {
	kept := relayedHeaders(h)
	l.mu.Lock()
	l.h = kept
	l.mu.Unlock()
}

// relayedHeaders is the relayed part of h, within the caps. Keys are taken in
// sorted order so the cap drops the same ones every time.
func relayedHeaders(h http.Header) http.Header {
	keys := make([]string, 0, len(h))
	for k := range h {
		if isRelayedLoopbackHeader(k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	kept := make(http.Header)
	values, size := 0, 0
	for _, k := range keys {
		for _, v := range h[k] {
			if values == maxRelayedHeaderValues || size+len(k)+len(v) > maxRelayedHeaderBytes {
				break
			}
			kept[k] = append(kept[k], v)
			values++
			size += len(k) + len(v)
		}
	}
	return kept
}

// captureFailure keeps the status, the relayed headers and the start of the
// body of a refused loopback response. The body is put back together so the
// driver still reads all of it.
func (l *loopbackRelay) captureFailure(resp *http.Response) {
	prefix, _ := io.ReadAll(io.LimitReader(resp.Body, maxRelayedErrorBody))
	resp.Body = replayedBody{Reader: io.MultiReader(bytes.NewReader(prefix), resp.Body), Closer: resp.Body}
	kept := relayedHeaders(resp.Header)
	l.mu.Lock()
	l.failStatus, l.failBody, l.failHeader = resp.StatusCode, prefix, kept
	l.mu.Unlock()
}

// clearFailure forgets a refusal once a later loopback response (a driver's
// retry) superseded it.
func (l *loopbackRelay) clearFailure() {
	l.mu.Lock()
	l.failStatus, l.failBody, l.failHeader = 0, nil, nil
	l.mu.Unlock()
}

// failureHeaders are the relayed headers of the refusal the latest loopback
// response carried, or nil.
func (l *loopbackRelay) failureHeaders() http.Header {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failStatus == 0 {
		return nil
	}
	return l.failHeader
}

// failure is the refusal the latest loopback response carried, when its body
// reads as an error the client can be given.
func (l *loopbackRelay) failure() (*APIError, int, bool) {
	if l == nil {
		return nil, 0, false
	}
	l.mu.Lock()
	status, body := l.failStatus, l.failBody
	l.mu.Unlock()
	if status == 0 {
		return nil, 0, false
	}
	apiErr, ok := parseLoopbackError(status, body)
	return apiErr, status, ok
}

type replayedBody struct {
	io.Reader
	io.Closer
}

// applyTo replaces any relayed headers in dst with the captured ones. It must
// run before the response is committed.
func (l *loopbackRelay) applyTo(dst http.Header) {
	for k := range dst {
		if isRelayedLoopbackHeader(k) {
			delete(dst, k)
		}
	}
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, v := range l.h {
		dst[k] = v
	}
	if l.end == nil {
		return
	}
	if served := l.end.served.Load(); served != nil {
		deleteServedLLMHeader(dst)
		dst[hdrServedLLM] = []string{served.slug}
		dst.Set(hdrServedModel, served.model)
	}
}

// servedModel is the model that answered on the inner hop, which was asked for
// model.
func (l *loopbackRelay) servedModel(model string) string {
	if l == nil {
		return model
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.end == nil {
		return model
	}
	if served := l.end.served.Load(); served != nil {
		return served.model
	}
	return model
}
