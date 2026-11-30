package plugin_sdk

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

func TestDefaultHTTPClient(t *testing.T) {
	client := DefaultHTTPClient()

	if client == nil {
		t.Fatal("DefaultHTTPClient returned nil")
	}

	if client.Timeout != 30*time.Second {
		t.Errorf("Expected 30s timeout, got %v", client.Timeout)
	}

	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatal("Expected *http.Transport")
	}

	if transport.Proxy == nil {
		t.Error("Expected the transport to honor the proxy environment (Proxy is nil)")
	}

	if transport.MaxIdleConns != 100 {
		t.Errorf("Expected 100 max idle conns, got %d", transport.MaxIdleConns)
	}

	if transport.MaxIdleConnsPerHost != 10 {
		t.Errorf("Expected 10 max idle conns per host, got %d", transport.MaxIdleConnsPerHost)
	}

	if transport.IdleConnTimeout != 90*time.Second {
		t.Errorf("Expected 90s idle conn timeout, got %v", transport.IdleConnTimeout)
	}

	if transport.TLSHandshakeTimeout != 10*time.Second {
		t.Errorf("Expected 10s TLS handshake timeout, got %v", transport.TLSHandshakeTimeout)
	}

	if transport.DialContext == nil {
		t.Error("Expected a DialContext")
	}

	if d := defaultDialer(); d.Timeout != 10*time.Second || d.KeepAlive != 30*time.Second {
		t.Errorf("Expected 10s dial timeout and 30s keep-alive, got %v and %v", d.Timeout, d.KeepAlive)
	}
}

func TestDefaultHTTPClient_ReturnsNewInstance(t *testing.T) {
	client1 := DefaultHTTPClient()
	client2 := DefaultHTTPClient()

	if client1 == client2 {
		t.Error("Expected different instances from each call")
	}
}

const proxyEnvHelper = "PLUGIN_SDK_PROXY_ENV_HELPER"

// TestDefaultHTTPClient_ProxyEnvironment proves the TAS-36 fix in the SDK:
// with HTTPS_PROXY set, a request goes through the proxy; with NO_PROXY
// matching the target, it goes direct. net/http reads the proxy environment
// once per process, so the check runs in a child process with a fresh one.
func TestDefaultHTTPClient_ProxyEnvironment(t *testing.T) {
	if os.Getenv(proxyEnvHelper) == "1" {
		runProxyEnvironmentCheck(t)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestDefaultHTTPClient_ProxyEnvironment$", "-test.v")
	cmd.Env = append(os.Environ(), proxyEnvHelper+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("proxy environment check failed: %v\n%s", err, out)
	}
}

func runProxyEnvironmentCheck(t *testing.T) {
	backend := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "backend")
	}))
	defer backend.Close()

	// A forward proxy on loopback (an internal address, like a corporate
	// proxy). It records each CONNECT and tunnels it to the backend.
	var mu sync.Mutex
	var connects []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		mu.Lock()
		connects = append(connects, r.Host)
		mu.Unlock()
		upstream, err := net.Dial("tcp", backend.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, _ := w.(http.Hijacker)
		conn, buf, err := hj.Hijack()
		if err != nil {
			upstream.Close()
			return
		}
		_, _ = conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
		go func() { _, _ = io.Copy(upstream, buf); upstream.Close() }()
		go func() { _, _ = io.Copy(conn, upstream); conn.Close() }()
	}))
	defer proxy.Close()

	// Nothing in this process has read the proxy environment yet.
	for k, v := range map[string]string{
		"HTTPS_PROXY": proxy.URL, "https_proxy": "",
		"HTTP_PROXY": "", "http_proxy": "",
		"NO_PROXY": "direct.example.test", "no_proxy": "",
		"REQUEST_METHOD": "",
	} {
		if err := os.Setenv(k, v); err != nil {
			t.Fatal(err)
		}
	}

	client := DefaultHTTPClient()
	transport := client.Transport.(*http.Transport)
	// Test plumbing only: trust the backend's certificate (it names
	// example.com) and send direct dials to the backend, recording where the
	// client dialled. The proxy decision under test is the client's own.
	transport.TLSClientConfig = &tls.Config{
		RootCAs:    backend.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
		ServerName: "example.com",
	}
	var dials []string
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		dials = append(dials, addr)
		mu.Unlock()
		if addr == proxy.Listener.Addr().String() {
			return dial(ctx, network, addr)
		}
		return dial(ctx, network, backend.Listener.Addr().String())
	}

	get := func(url string) {
		t.Helper()
		resp, err := client.Get(url)
		if err != nil {
			t.Fatalf("GET %s: %v", url, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(body) != "backend" {
			t.Fatalf("GET %s: body %q", url, body)
		}
	}

	get("https://proxied.example.test/")
	mu.Lock()
	if len(connects) != 1 || connects[0] != "proxied.example.test:443" {
		t.Errorf("expected one CONNECT proxied.example.test:443 through HTTPS_PROXY, got %v", connects)
	}
	if len(dials) != 1 || dials[0] != proxy.Listener.Addr().String() {
		t.Errorf("expected the only dial to be the proxy, got %v", dials)
	}
	connects, dials = nil, nil
	mu.Unlock()

	get("https://direct.example.test/")
	mu.Lock()
	defer mu.Unlock()
	if len(connects) != 0 {
		t.Errorf("a NO_PROXY target must not go through the proxy, got CONNECT %v", connects)
	}
	if len(dials) != 1 || dials[0] != "direct.example.test:443" {
		t.Errorf("expected a direct dial to direct.example.test:443, got %v", dials)
	}
}
