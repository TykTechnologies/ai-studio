package plugin_sdk

import (
	"net"
	"net/http"
	"time"
)

// DefaultHTTPClient returns an HTTP client with sensible defaults for plugin use.
// Plugins should reuse this client across requests for connection pooling.
//
// Defaults:
//   - 30 second overall timeout
//   - 10 second dial timeout
//   - 10 second TLS handshake timeout
//   - 100 max idle connections, 10 per host
//   - 90 second idle connection timeout
//
// The transport is a clone of http.DefaultTransport, so it honors the proxy
// environment (HTTP_PROXY, HTTPS_PROXY, NO_PROXY), which AI Studio and the
// Microgateway pass to plugins, and keeps HTTP/2 negotiation.
//
// Plugins can also create their own http.Client if different settings are needed.
func DefaultHTTPClient() *http.Client {
	var transport *http.Transport
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = t.Clone()
	} else {
		// http.DefaultTransport was replaced (by instrumentation, say).
		transport = &http.Transport{ForceAttemptHTTP2: true}
	}
	transport.Proxy = http.ProxyFromEnvironment
	transport.MaxIdleConns = 100
	transport.MaxIdleConnsPerHost = 10
	transport.IdleConnTimeout = 90 * time.Second
	transport.TLSHandshakeTimeout = 10 * time.Second
	transport.DialContext = defaultDialer().DialContext
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: transport,
	}
}

// defaultDialer is the dialer DefaultHTTPClient connects with: 10 second
// dial timeout, 30 second TCP keep-alive.
func defaultDialer() *net.Dialer {
	return &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
}
