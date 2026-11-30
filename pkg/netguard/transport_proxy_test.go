package netguard_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard/netguardtest"
)

// The guarded upstream transports (HTTPTransport, Exemption.HTTPTransport,
// ValidatingHTTPTransport) behind a forward proxy on an internal address, as
// a corporate egress proxy usually is (midsommar-clean-axxn.6, TAS-36). In
// 2.3.0 every dial was guarded, including the one to the proxy, so they
// refused to work behind it.

// proxyEnv is a loopback forward proxy routing the test's target names to
// local backends, with default blocking (LLM_UPSTREAM_BLOCK_INTERNAL unset)
// and stubbed DNS: *.example.com is public, *.corp.internal internal.
type proxyEnv struct {
	proxy    *netguardtest.ForwardProxy
	tlsCerts *http.Transport // trusts the HTTPS backend's certificate
	direct   string          // "localhost:port" of a backend the proxy is bypassed for
}

func newProxyEnv(t *testing.T) *proxyEnv {
	t.Helper()
	t.Setenv(netguard.EnvAllowedHosts, "")
	t.Setenv(netguard.EnvAllowInternal, "")
	t.Setenv(netguard.EnvAllowedInternalHosts, "")
	netguardtest.BlockInternal(t)
	netguardtest.StubLookupIP(t, map[string]string{
		"db.corp.internal":    "10.0.0.5",
		"other.corp.internal": "10.0.0.7",
		"unresolvable.test":   "",
	})
	answer := func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "upstream:"+r.Host) }
	plain := httptest.NewServer(http.HandlerFunc(answer))
	t.Cleanup(plain.Close)
	secure := httptest.NewTLSServer(http.HandlerFunc(answer))
	t.Cleanup(secure.Close)
	plainAddr, secureAddr := plain.Listener.Addr().String(), secure.Listener.Addr().String()
	proxy := netguardtest.NewForwardProxy(t, map[string]string{
		"api.example.com:80":   plainAddr,
		"api.example.com:443":  secureAddr,
		"db.corp.internal:80":  plainAddr,
		"db.corp.internal:443": secureAddr,
		"10.0.0.6:80":          plainAddr,
	})
	_, port, _ := net.SplitHostPort(plainAddr)
	direct := "localhost:" + port
	netguardtest.StubProxy(t, proxy.URL, "localhost")
	return &proxyEnv{proxy: proxy, tlsCerts: secure.Client().Transport.(*http.Transport), direct: direct}
}

// withCerts returns rt trusting the HTTPS backend, when rt is an
// *http.Transport (a fresh one, never a shared one).
func (e *proxyEnv) withCerts(rt http.RoundTripper) http.RoundTripper {
	if tr, ok := rt.(*http.Transport); ok {
		tr.TLSClientConfig = e.tlsCerts.TLSClientConfig.Clone()
	}
	return rt
}

func get(t *testing.T, rt http.RoundTripper, target string) (string, error) {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	resp, err := (&http.Client{Transport: rt}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d (%s)", target, resp.StatusCode, body)
	}
	return string(body), nil
}

// transports are the three guarded transports, built fresh where they can
// be (Exemption.HTTPTransport is shared per host set by design).
func transports() map[string]func(netguard.Exemption) http.RoundTripper {
	return map[string]func(netguard.Exemption) http.RoundTripper{
		"HTTPTransport": func(e netguard.Exemption) http.RoundTripper {
			if len(e.Hosts()) > 0 {
				return e.Transport()
			}
			return netguard.HTTPTransport()
		},
		"Exemption.HTTPTransport": func(e netguard.Exemption) http.RoundTripper { return e.HTTPTransport() },
		"ValidatingHTTPTransport": func(netguard.Exemption) http.RoundTripper { return netguard.ValidatingHTTPTransport() },
	}
}

func wantRefusal(t *testing.T, err error, host string) {
	t.Helper()
	msg, ok := netguard.Refusal(err)
	if !ok {
		t.Fatalf("error = %v, want a policy refusal", err)
	}
	if !strings.Contains(msg, host) || !strings.Contains(msg, netguard.EnvBlockInternal) {
		t.Fatalf("refusal %q does not name %q and %s", msg, host, netguard.EnvBlockInternal)
	}
}

// Public targets (HTTP and HTTPS) go through the internal proxy; internal
// targets, by name, by IP literal or unresolvable, are refused before the
// proxy sees anything, with an error naming the host and the setting.
func TestGuardedTransports_InternalProxy(t *testing.T) {
	for name, build := range transports() {
		t.Run(name, func(t *testing.T) {
			env := newProxyEnv(t)
			rt := build(netguard.Exemption{})

			body, err := get(t, rt, "http://api.example.com/v1/models")
			if err != nil {
				t.Fatalf("public HTTP target through an internal proxy: %v", err)
			}
			if body != "upstream:api.example.com" {
				t.Fatalf("body = %q", body)
			}
			if name == "HTTPTransport" {
				rt := env.withCerts(netguard.HTTPTransport())
				if _, err := get(t, rt, "https://api.example.com/v1/models"); err != nil {
					t.Fatalf("public HTTPS target through an internal proxy: %v", err)
				}
			}
			seenBefore := len(env.proxy.Seen())

			for _, target := range []struct{ url, host string }{
				{"http://db.corp.internal/", "db.corp.internal"},
				{"https://db.corp.internal/", "db.corp.internal"},
				{"http://10.0.0.6/", "10.0.0.6"},
				{"http://unresolvable.test/", "unresolvable.test"},
			} {
				_, err := get(t, rt, target.url)
				wantRefusal(t, err, target.host)
			}
			if seen := env.proxy.Seen(); len(seen) != seenBefore {
				t.Fatalf("refused targets reached the proxy: %v", seen[seenBefore:])
			}
		})
	}
}

// A target named in LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS, or in the asset's
// own exemption, goes through the proxy; the exemption covers only its own
// hosts.
func TestGuardedTransports_InternalProxy_ExemptTargets(t *testing.T) {
	for name, build := range transports() {
		t.Run(name+"/allowed internal hosts", func(t *testing.T) {
			env := newProxyEnv(t)
			t.Setenv(netguard.EnvAllowedInternalHosts, ".corp.internal")
			if _, err := get(t, build(netguard.Exemption{}), "http://db.corp.internal/"); err != nil {
				t.Fatalf("allowlisted internal target through the proxy: %v", err)
			}
			if len(env.proxy.Seen()) != 1 {
				t.Fatalf("proxy saw %v, want one request", env.proxy.Seen())
			}
		})
		if name == "ValidatingHTTPTransport" {
			continue // has no asset exemption
		}
		t.Run(name+"/asset exemption", func(t *testing.T) {
			env := newProxyEnv(t)
			asset := netguard.ExemptionFor(true, "http://db.corp.internal:80/v1")
			rt := build(asset)
			if _, err := get(t, rt, "http://db.corp.internal/"); err != nil {
				t.Fatalf("the asset's own internal host through the proxy: %v", err)
			}
			_, err := get(t, rt, "http://other.corp.internal/")
			wantRefusal(t, err, "other.corp.internal")
			if len(env.proxy.Seen()) != 1 {
				t.Fatalf("proxy saw %v, want only the exempt request", env.proxy.Seen())
			}
		})
	}
}

// Allowlisting the proxy host (the 2.3.0 workaround) still lets the proxy be
// used, and no longer switches off the check of proxied targets.
func TestGuardedTransports_InternalProxy_AllowlistedProxyKeepsTargetCheck(t *testing.T) {
	for name, build := range transports() {
		t.Run(name, func(t *testing.T) {
			env := newProxyEnv(t)
			t.Setenv(netguard.EnvAllowedInternalHosts, "127.0.0.1")
			rt := build(netguard.Exemption{})
			if _, err := get(t, rt, "http://api.example.com/"); err != nil {
				t.Fatalf("public target: %v", err)
			}
			_, err := get(t, rt, "http://db.corp.internal/")
			wantRefusal(t, err, "db.corp.internal")
			if len(env.proxy.Seen()) != 1 {
				t.Fatalf("proxy saw %v, want only the public request", env.proxy.Seen())
			}
		})
	}
}

// A NO_PROXY target is dialled directly, so the dial guard applies to it as
// before, and no name lookup is made for it.
func TestGuardedTransports_InternalProxy_NoProxyTargetIsDialGuarded(t *testing.T) {
	for name, build := range transports() {
		t.Run(name, func(t *testing.T) {
			env := newProxyEnv(t)
			_, err := get(t, build(netguard.Exemption{}), "http://"+env.direct+"/")
			if _, ok := netguard.Refusal(err); !ok || !strings.Contains(err.Error(), netguard.EnvBlockInternal) {
				t.Fatalf("NO_PROXY internal target = %v, want the dial guard's refusal", err)
			}
			if len(env.proxy.Seen()) != 0 {
				t.Fatalf("NO_PROXY target reached the proxy: %v", env.proxy.Seen())
			}
		})
	}
}

// LLM_UPSTREAM_BLOCK_INTERNAL=false: no target check behind the proxy, as
// before.
func TestGuardedTransports_InternalProxy_BlockingOff(t *testing.T) {
	for name, build := range transports() {
		t.Run(name, func(t *testing.T) {
			env := newProxyEnv(t)
			netguardtest.AllowInternal(t)
			rt := build(netguard.Exemption{})
			for _, target := range []string{"http://db.corp.internal/", "http://10.0.0.6/"} {
				if _, err := get(t, rt, target); err != nil {
					t.Fatalf("%s with blocking off: %v", target, err)
				}
			}
			if len(env.proxy.Seen()) != 2 {
				t.Fatalf("proxy saw %v, want two requests", env.proxy.Seen())
			}
		})
	}
}

// Behind a proxy the check runs per request, not per connection, so a
// connection to the proxy opened for an exempt asset's request does not carry
// another asset's request to the same internal host past the check.
func TestPooledByExemption_InternalProxy(t *testing.T) {
	env := newProxyEnv(t)
	client := &http.Client{Transport: netguard.PooledByExemption(func(e netguard.Exemption) http.RoundTripper { return e.Transport() })}
	do := func(ctx context.Context) error {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://db.corp.internal/", nil)
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	exempt := netguard.ExemptionFor(true, "http://db.corp.internal").WithContext(context.Background())
	if err := do(exempt); err != nil {
		t.Fatalf("exempt request: %v", err)
	}
	wantRefusal(t, do(context.Background()), "db.corp.internal")
	if err := do(exempt); err != nil {
		t.Fatalf("exempt request, second time: %v", err)
	}
	if len(env.proxy.Seen()) != 2 {
		t.Fatalf("proxy saw %v, want the two exempt requests", env.proxy.Seen())
	}
}
