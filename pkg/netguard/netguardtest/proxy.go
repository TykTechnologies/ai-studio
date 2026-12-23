package netguardtest

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
)

// StubProxy sends every request of the guarded transports
// (netguard.ProxyFromEnvironment) through proxyURL for the rest of the test,
// except those whose host is in noProxy, as NO_PROXY would.
func StubProxy(t testing.TB, proxyURL string, noProxy ...string) {
	t.Helper()
	u, err := url.Parse(proxyURL)
	if err != nil {
		t.Fatal(err)
	}
	orig := netguard.ProxyFromEnvironment
	netguard.ProxyFromEnvironment = func(req *http.Request) (*url.URL, error) {
		for _, h := range noProxy {
			if req.URL.Hostname() == h {
				return nil, nil
			}
		}
		return u, nil
	}
	t.Cleanup(func() { netguard.ProxyFromEnvironment = orig })
}

// ForwardProxy is a loopback HTTP forward proxy, so on an internal address
// like a corporate egress proxy: it tunnels CONNECT requests and forwards
// absolute-URI requests (streaming responses as they arrive) to the backend
// routed for the target, and answers 502 for any other target.
type ForwardProxy struct {
	// URL is the proxy's URL, for StubProxy or HTTPS_PROXY.
	URL string

	routes map[string]string
	mu     sync.Mutex
	seen   []string
}

// NewForwardProxy starts a ForwardProxy for the rest of the test. routes maps
// a target "host:port" (as the client asks for it) to the "host:port" of the
// backend that answers for it.
func NewForwardProxy(t testing.TB, routes map[string]string) *ForwardProxy {
	t.Helper()
	p := &ForwardProxy{routes: routes}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	p.URL = srv.URL
	return p
}

// Seen returns the targets ("host:port") the proxy was asked for, in order.
func (p *ForwardProxy) Seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.seen...)
}

func (p *ForwardProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	target := r.Host
	if r.Method != http.MethodConnect {
		target = r.URL.Host
		if r.URL.Port() == "" {
			target = net.JoinHostPort(r.URL.Hostname(), "80")
		}
	}
	p.mu.Lock()
	p.seen = append(p.seen, target)
	p.mu.Unlock()
	backend, ok := p.routes[target]
	if !ok {
		http.Error(w, "no route to "+target, http.StatusBadGateway)
		return
	}
	if r.Method == http.MethodConnect {
		p.tunnel(w, backend)
		return
	}
	// The body is read first: the server closes it once the answer begins, and
	// a transport still reading it then drops the backend's connection.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	r.Body, r.ContentLength, r.TransferEncoding = io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = backend
		},
		Transport:     &http.Transport{},
		FlushInterval: -1,
	}
	rp.ServeHTTP(w, r)
}

func (p *ForwardProxy) tunnel(w http.ResponseWriter, backend string) {
	upstream, err := net.Dial("tcp", backend)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	client, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		client.Close()
		upstream.Close()
		return
	}
	go func() {
		io.Copy(upstream, client)
		upstream.Close()
	}()
	go func() {
		io.Copy(client, upstream)
		client.Close()
	}()
}
