package integration

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	brokenStreamBody  = `{"model":"gpt-4","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	brokenStreamStart = "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Sure.\"},\"finish_reason\":null}]}\n\n"
	brokenStreamPath  = "/llm/call/mock-openai/v1/chat/completions"
)

// breakingVendor sends the start of a stream and then drops the connection. A
// request whose body holds "whole" gets the rest once more is closed.
func breakingVendor(t *testing.T) (url string, more chan struct{}) {
	more = make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(brokenStreamStart))
		w.(http.Flusher).Flush()
		if !strings.Contains(string(body), "whole") {
			panic(http.ErrAbortHandler)
		}
		select {
		case <-more:
		case <-r.Context().Done():
		}
		_, _ = w.Write([]byte("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, more
}

// setupBreaking boots the assembled Microgateway in front of a breakingVendor,
// with everything on that puts a writer around the server's: Server-Timing,
// tracing, metrics, a rate limit and overload protection.
func setupBreaking(t *testing.T, configure func(cfg *config.Config)) (baseURL string, more chan struct{}) {
	t.Setenv("ALLOW_INTERNAL_NETWORK_ACCESS", "true")
	vendor, more := breakingVendor(t)
	collector := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(collector.Close)
	baseURL, _ = setupTrafficTestConfigured(t, func(cfg *config.Config) {
		cfg.Gateway.ServerTiming = true
		cfg.Gateway.OverloadSheddingEnabled = true
		cfg.Gateway.OverloadMemoryThreshold = 0.99
		cfg.Observability.EnableMetrics = true
		cfg.Observability.MetricsAllowUnauthenticated = true
		cfg.Observability.EnableTracing = true
		cfg.Observability.TracingEndpoint = collector.URL
		if configure != nil {
			configure(cfg)
		}
	}, func(db *gorm.DB, llm *mgwdb.LLM, _ *mgwdb.App) {
		rules, err := json.Marshal([]ratelimit.Rule{{
			Name: "all", Enabled: true, LimitType: ratelimit.LimitRequests, LimitValue: 50, WindowSeconds: 60,
			Dimensions: []string{ratelimit.DimAppID}, CounterGroup: "all",
		}})
		require.NoError(t, err)
		require.NoError(t, db.Model(llm).Updates(map[string]any{"endpoint": vendor, "rate_limit_rules": rules}).Error)
	})
	return baseURL, more
}

// On the wire of the assembled Microgateway: when the vendor's connection
// breaks in the middle of a stream, what was sent arrives, the end of the body
// does not, and the gateway goes on serving.
func TestBrokenStream_HTTP1(t *testing.T) {
	baseURL, _ := setupBreaking(t, nil)
	for range 2 {
		conn, err := net.Dial("tcp", strings.TrimPrefix(baseURL, "http://"))
		require.NoError(t, err)
		_, err = fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
			brokenStreamPath, trafficTestToken, len(brokenStreamBody), brokenStreamBody)
		require.NoError(t, err)
		_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
		read, err := io.ReadAll(conn)
		require.NoError(t, err, "the gateway closes the connection")
		_ = conn.Close()
		wire := string(read)
		require.True(t, strings.HasPrefix(wire, "HTTP/1.1 200 OK\r\n"), wire)
		for _, want := range []string{"Transfer-Encoding: chunked", "Server-Timing:", "X-Ratelimit-Limit: 50", brokenStreamStart} {
			assert.Contains(t, wire, want)
		}
		assert.NotContains(t, wire, "\r\n0\r\n")
	}
}

// Over TLS the Microgateway speaks HTTP/2: only the broken stream is reset,
// and another one on the same connection is read to its end.
func TestBrokenStream_HTTP2(t *testing.T) {
	certs := httptest.NewUnstartedServer(nil)
	certs.StartTLS()
	pair := certs.TLS.Certificates[0]
	certs.Close()
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]}), 0o600))
	require.NoError(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0o600))
	baseURL, more := setupBreaking(t, func(cfg *config.Config) {
		cfg.Server.TLSEnabled, cfg.Server.TLSCertPath, cfg.Server.TLSKeyPath = true, certFile, keyFile
	})

	transport := &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} // the test's own certificate
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	conns := map[string]bool{}
	post := func(body string) *http.Response {
		ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
			GotConn: func(i httptrace.GotConnInfo) { conns[i.Conn.LocalAddr().String()] = true }})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+brokenStreamPath, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+trafficTestToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Equal(t, 2, resp.ProtoMajor)
		return resp
	}

	whole := post(strings.Replace(brokenStreamBody, "hi", "whole", 1))
	defer whole.Body.Close()
	broken := post(brokenStreamBody)
	defer broken.Body.Close()
	got, err := io.ReadAll(broken.Body)
	assert.ErrorContains(t, err, "stream error")
	assert.Equal(t, brokenStreamStart, string(got))

	close(more)
	got, err = io.ReadAll(whole.Body)
	assert.NoError(t, err)
	assert.True(t, strings.HasSuffix(string(got), "data: [DONE]\n\n"), string(got))
	assert.Len(t, conns, 1, "both streams were on one connection")
}
