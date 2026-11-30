package marketplace

import (
	"context"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard/netguardtest"
)

// TAS-36: marketplace index and manifest fetches honor HTTPS_PROXY /
// HTTP_PROXY / NO_PROXY (midsommar-clean-axxn.7). The proxy is on a loopback
// address, an internal one, as corporate egress proxies usually are.

const testManifestYAML = `id: demo
name: Demo
version: 1.0.0
oci:
  registry: registry.example.com
  repository: plugins/demo
  tag: 1.0.0
capabilities:
  hooks: [post_auth]
`

const testIndexETag = `"index-v1"`

// marketplaceHandler serves index.yaml (304 for a matching If-None-Match) and
// manifest.yaml, counting requests.
func marketplaceHandler(hits *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/index.yaml":
			if r.Header.Get("If-None-Match") == testIndexETag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", testIndexETag)
			_, _ = w.Write([]byte(testIndexYAML))
		case "/manifest.yaml":
			_, _ = w.Write([]byte(testManifestYAML))
		default:
			http.NotFound(w, r)
		}
	})
}

// proxyFixture is a public-named marketplace (marketplace.example.com,
// resolving to a public address) reachable only through a loopback forward
// proxy, with default internal-address blocking.
type proxyFixture struct {
	proxy   *netguardtest.ForwardProxy
	hits    *atomic.Int32
	backend string // "127.0.0.1:port"
}

func newProxyFixture(t *testing.T, routes ...string) *proxyFixture {
	t.Helper()
	t.Setenv(netguard.EnvAllowInternal, "")
	t.Setenv(netguard.EnvAllowedInternalHosts, "")
	t.Setenv(netguard.EnvAllowedHosts, "")
	netguardtest.StubLookupIP(t, map[string]string{"index.corp.example": ""})
	hits := &atomic.Int32{}
	srv := httptest.NewServer(marketplaceHandler(hits))
	t.Cleanup(srv.Close)
	backend := srv.Listener.Addr().String()
	r := map[string]string{}
	for _, target := range append([]string{"marketplace.example.com:80"}, routes...) {
		r[target] = backend
	}
	return &proxyFixture{proxy: netguardtest.NewForwardProxy(t, r), hits: hits, backend: backend}
}

// With a proxy configured, FetchIndex, FetchManifest and
// FetchIndexConditional (a 304 and a forced refresh included) reach the
// marketplace through it.
func TestFetcherThroughProxy(t *testing.T) {
	fx := newProxyFixture(t)
	netguardtest.StubProxy(t, fx.proxy.URL)
	f := NewFetcher(5 * time.Second)
	ctx := context.Background()
	const base = "http://marketplace.example.com"

	index, meta, err := f.FetchIndex(ctx, base+"/index.yaml")
	require.NoError(t, err)
	assert.Contains(t, index.Plugins, "demo")
	assert.Equal(t, testIndexETag, meta.ETag)

	manifest, err := f.FetchManifest(ctx, base+"/manifest.yaml")
	require.NoError(t, err)
	assert.Equal(t, "demo", manifest.ID)

	_, _, modified, err := f.FetchIndexConditional(ctx, base+"/index.yaml", testIndexETag, time.Time{}, false)
	require.NoError(t, err)
	assert.False(t, modified, "304 through the proxy")

	index, _, modified, err = f.FetchIndexConditional(ctx, base+"/index.yaml", testIndexETag, time.Time{}, true)
	require.NoError(t, err)
	assert.True(t, modified)
	assert.Contains(t, index.Plugins, "demo")

	assert.Len(t, fx.proxy.Seen(), 4)
	for _, target := range fx.proxy.Seen() {
		assert.Equal(t, "marketplace.example.com:80", target)
	}
	assert.Equal(t, int32(4), fx.hits.Load())
}

// With no proxy configured, fetches connect directly and the proxy sees
// nothing.
func TestFetcherWithoutProxyConnectsDirect(t *testing.T) {
	fx := newProxyFixture(t)
	orig := netguard.ProxyFromEnvironment
	netguard.ProxyFromEnvironment = func(*http.Request) (*url.URL, error) { return nil, nil }
	t.Cleanup(func() { netguard.ProxyFromEnvironment = orig })
	// The marketplace is on loopback here, so the operator allows its name.
	t.Setenv(netguard.EnvAllowedInternalHosts, "localhost")
	_, port, _ := net.SplitHostPort(fx.backend)

	f := NewFetcher(5 * time.Second)
	index, _, err := f.FetchIndex(context.Background(), "http://localhost:"+port+"/index.yaml")
	require.NoError(t, err)
	assert.Contains(t, index.Plugins, "demo")
	_, err = f.FetchManifest(context.Background(), "http://localhost:"+port+"/manifest.yaml")
	require.NoError(t, err)
	_, _, modified, err := f.FetchIndexConditional(context.Background(), "http://localhost:"+port+"/index.yaml", testIndexETag, time.Time{}, false)
	require.NoError(t, err)
	assert.False(t, modified)

	assert.Empty(t, fx.proxy.Seen())
	assert.Equal(t, int32(3), fx.hits.Load())
}

// A NO_PROXY target bypasses the proxy and is dial-guarded: an internal
// address is refused, naming the host and the setting.
func TestFetcherNoProxyTargetIsDialGuarded(t *testing.T) {
	fx := newProxyFixture(t)
	netguardtest.StubProxy(t, fx.proxy.URL, "localhost")
	_, port, _ := net.SplitHostPort(fx.backend)

	_, _, err := NewFetcher(5*time.Second).FetchIndex(context.Background(), "http://localhost:"+port+"/index.yaml")
	refused := &HostRefusedError{}
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, "localhost", refused.Host)
	assert.Empty(t, fx.proxy.Seen())
	assert.Zero(t, fx.hits.Load())
}

// Behind a proxy, an index host that does not resolve on this host (a
// proxy-only network) is refused, when the source is added and when it is
// fetched, with an error naming the host and
// LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS; listing it there lets the fetch go
// through the proxy.
func TestFetcherUnresolvableHostBehindProxy(t *testing.T) {
	fx := newProxyFixture(t, "index.corp.example:80")
	netguardtest.StubProxy(t, fx.proxy.URL)
	const indexURL = "http://index.corp.example/index.yaml"
	f := NewFetcher(5 * time.Second)

	for name, err := range map[string]error{
		"add":   CheckIndexURL(indexURL),
		"fetch": func() error { _, _, err := f.FetchIndex(context.Background(), indexURL); return err }(),
		"sync": func() error {
			_, _, _, err := f.FetchIndexConditional(context.Background(), indexURL, "", time.Time{}, false)
			return err
		}(),
	} {
		require.ErrorIs(t, err, ErrFetchFailed, name)
		assert.Contains(t, err.Error(), `"index.corp.example"`, name)
		assert.Contains(t, err.Error(), netguard.EnvAllowedInternalHosts, name)
	}
	assert.Empty(t, fx.proxy.Seen(), "the refused host reached the proxy")

	t.Setenv(netguard.EnvAllowedInternalHosts, "index.corp.example")
	require.NoError(t, CheckIndexURL(indexURL))
	index, _, err := f.FetchIndex(context.Background(), indexURL)
	require.NoError(t, err)
	assert.Contains(t, index.Plugins, "demo")
	assert.Equal(t, []string{"index.corp.example:80"}, fx.proxy.Seen())
}

// The real environment variables, in a fresh process (http.ProxyFromEnvironment
// reads them once per process): with HTTPS_PROXY set, an https index is
// fetched through the proxy (CONNECT); a NO_PROXY host is not sent to it.
func TestFetcherHonorsProxyEnvironment(t *testing.T) {
	if os.Getenv("MARKETPLACE_PROXY_ENV_CHILD") == "1" {
		proxyEnvChild(t)
		return
	}
	var hits atomic.Int32
	tlsSrv := httptest.NewTLSServer(marketplaceHandler(&hits))
	t.Cleanup(tlsSrv.Close)
	proxy := netguardtest.NewForwardProxy(t, map[string]string{
		"marketplace.example.com:443": tlsSrv.Listener.Addr().String(),
	})
	certFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw}), 0o600))

	cmd := exec.Command(os.Args[0], "-test.run=^TestFetcherHonorsProxyEnvironment$", "-test.count=1")
	cmd.Env = append(os.Environ(),
		"MARKETPLACE_PROXY_ENV_CHILD=1",
		"HTTPS_PROXY="+proxy.URL, "HTTP_PROXY=", "https_proxy=", "http_proxy=",
		"NO_PROXY=bypass.example.com", "no_proxy=",
		"SSL_CERT_FILE="+certFile,
		netguard.EnvAllowInternal+"=", netguard.EnvAllowedInternalHosts+"=", netguard.EnvAllowedHosts+"=",
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Equal(t, []string{"marketplace.example.com:443"}, proxy.Seen(), "the bypass host reached the proxy")
	assert.Equal(t, int32(2), hits.Load())
}

// proxyEnvChild runs in the subprocess, with the parent's proxy in the
// environment.
func proxyEnvChild(t *testing.T) {
	netguardtest.StubLookupIP(t, nil) // every name is public
	f := NewFetcher(5 * time.Second)
	index, _, err := f.FetchIndex(context.Background(), "https://marketplace.example.com/index.yaml")
	require.NoError(t, err)
	assert.Contains(t, index.Plugins, "demo")
	_, err = f.FetchManifest(context.Background(), "https://marketplace.example.com/manifest.yaml")
	require.NoError(t, err)

	// NO_PROXY: dialled directly, so it does not reach the proxy (and the
	// made-up name fails to connect).
	_, _, err = f.FetchIndex(context.Background(), "https://bypass.example.com/index.yaml")
	assert.ErrorIs(t, err, ErrFetchFailed)
}
