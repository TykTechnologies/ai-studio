package netguard

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"sync"
)

// ProxyFromEnvironment picks the forward proxy for a guarded transport's
// request (HTTPS_PROXY / HTTP_PROXY, NO_PROXY honoured). A variable so tests
// in any package can set a proxy (netguardtest.StubProxy):
// http.ProxyFromEnvironment reads the environment once per process.
var ProxyFromEnvironment = http.ProxyFromEnvironment

// guardProxy wires transport's Proxy and DialContext for one guarded dial
// rule, so the transport works behind a forward proxy on an internal address
// (a corporate egress proxy usually is one). It is the one place both guarded
// transports (httpTransport and PluginHTTPTransportFor) keep their proxy
// bookkeeping.
//
// Behind a proxy the dial goes to the proxy, which is operator configuration,
// not a destination taken from stored configuration: the proxy endpoint is
// recorded when a request is handed to it and dialled unguarded. The
// request's target is never dialled by this process then, so checkTarget
// applies the rule to it by name (resolving it) before the request reaches
// the proxy. The trade-off: connect-time DNS-rebinding protection does not
// apply to a proxied target (the proxy resolves it again), and the proxy is
// responsible for egress. A request that bypasses the proxy (no proxy
// configured, or a NO_PROXY match) is dialled as before: unguarded when
// exemptHost(host), otherwise by guarded, on the exact address connected.
func guardProxy(transport *http.Transport, guarded *net.Dialer, exemptHost func(host string) bool, checkTarget func(host string) error) {
	unguarded := newUnguardedDialer()
	var proxies sync.Map // "host:port" of each proxy endpoint in use
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		proxyURL, err := ProxyFromEnvironment(req)
		if err != nil || proxyURL == nil {
			return proxyURL, err
		}
		if err := checkTarget(req.URL.Hostname()); err != nil {
			return nil, err
		}
		proxies.Store(proxyAddress(proxyURL), true)
		return proxyURL, nil
	}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			host = address
		}
		if _, isProxy := proxies.Load(address); isProxy || exemptHost(host) {
			return unguarded.DialContext(ctx, network, address)
		}
		return guarded.DialContext(ctx, network, address)
	}
}

// proxyAddress is the "host:port" the transport dials for proxyURL.
func proxyAddress(proxyURL *url.URL) string {
	port := proxyURL.Port()
	if port == "" {
		switch proxyURL.Scheme {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(proxyURL.Hostname(), port)
}
