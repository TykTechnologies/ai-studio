package server

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
)

func headerCert(t *testing.T, id string) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	u, err := url.Parse(id)
	require.NoError(t, err)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), URIs: []*url.URL{u}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return cert
}

// Which certificate, if any, token auth gets from the header (TAS-84 znqr.65).
func TestClientCertificateHeader(t *testing.T) {
	bot, issuer, own := headerCert(t, "spiffe://example.org/bot"), headerCert(t, "https://ca.example.org"), headerCert(t, "spiffe://example.org/lb")
	armor := func(certs ...*x509.Certificate) string {
		var b bytes.Buffer
		for _, c := range certs {
			_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
		}
		return b.String()
	}
	// ALB escapes all but +, = and /; nginx and Envoy also those.
	alb := func(s string) string {
		return strings.NewReplacer("%2B", "+", "%3D", "=", "%2F", "/").Replace(strings.ReplaceAll(url.QueryEscape(s), "+", "%20"))
	}
	nginx := func(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }
	sf := func(c *x509.Certificate) string { return ":" + base64.StdEncoding.EncodeToString(c.Raw) + ":" }
	repeat := func(c *x509.Certificate, n int) []*x509.Certificate { return slices.Repeat([]*x509.Certificate{c}, n) }
	const lb, client = "10.1.2.3:4711", "192.0.2.1:4711"
	const none, unreadable, tooLarge = "none", "unreadable", "too large"

	for name, tc := range map[string]struct {
		format string
		peer   string
		leaf   []string
		chain  []string
		want   string // the leaf's SPIFFE ID, none, unreadable or tooLarge
		certs  int
	}{
		"ALB, leaf":                  {leaf: []string{alb(armor(bot))}, want: "bot", certs: 1},
		"ALB, chain":                 {leaf: []string{alb(armor(bot, issuer))}, want: "bot", certs: 2},
		"nginx":                      {leaf: []string{nginx(armor(bot))}, want: "bot", certs: 1},
		"IPv4-mapped peer":           {peer: "[::ffff:10.1.2.3]:4711", leaf: []string{nginx(armor(bot))}, want: "bot", certs: 1},
		"no header":                  {want: none},
		"empty":                      {leaf: []string{""}, want: none},
		"no SPIFFE ID":               {leaf: []string{nginx(armor(issuer))}, want: none},
		"untrusted peer":             {peer: client, leaf: []string{nginx(armor(bot))}, want: none},
		"untrusted peer, malformed":  {peer: client, leaf: []string{"x"}, want: none},
		"unknown peer":               {peer: "@", leaf: []string{nginx(armor(bot))}, want: none},
		"repeated":                   {leaf: []string{nginx(armor(bot)), nginx(armor(own))}, want: unreadable},
		"repeated, first empty":      {leaf: []string{"", nginx(armor(bot))}, want: unreadable},
		"not a certificate":          {leaf: []string{"hello"}, want: unreadable},
		"bad escape":                 {leaf: []string{"%zz"}, want: unreadable},
		"another PEM block":          {leaf: []string{nginx("-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----\n")}, want: unreadable},
		"trailing data":              {leaf: []string{nginx(armor(bot) + "x")}, want: unreadable},
		"a leaf that does not parse": {leaf: []string{nginx("-----BEGIN CERTIFICATE-----\n%%\n-----END CERTIFICATE-----\n" + armor(own))}, want: unreadable},
		"x-forwarded-client-cert":    {leaf: []string{`Hash=ab;URI=spiffe://example.org/bot`}, want: unreadable},
		"RFC 9440 as PEM":            {leaf: []string{sf(bot)}, want: unreadable},

		"RFC 9440":                                  {format: "rfc9440", leaf: []string{sf(bot)}, want: "bot", certs: 1},
		"RFC 9440, chain":                           {format: "rfc9440", leaf: []string{sf(bot)}, chain: []string{sf(issuer) + ", " + sf(own), sf(issuer)}, want: "bot", certs: 4},
		"RFC 9440, no leaf":                         {format: "rfc9440", chain: []string{sf(bot)}, want: none},
		"RFC 9440, bad chain":                       {format: "rfc9440", leaf: []string{sf(bot)}, chain: []string{"x"}, want: unreadable},
		"RFC 9440, repeated":                        {format: "rfc9440", leaf: []string{sf(bot), sf(own)}, want: unreadable},
		"RFC 9440, list":                            {format: "rfc9440", leaf: []string{sf(bot) + "," + sf(own)}, want: unreadable},
		"RFC 9440, not DER":                         {format: "rfc9440", leaf: []string{":AAAA:"}, want: unreadable},
		"RFC 9440, PEM":                             {format: "rfc9440", leaf: []string{nginx(armor(bot))}, want: unreadable},
		"as many certificates as allowed":           {leaf: []string{nginx(armor(repeat(bot, 10)...))}, want: "bot", certs: 10},
		"too many certificates":                     {leaf: []string{nginx(armor(repeat(bot, 11)...))}, want: tooLarge},
		"too many bytes":                            {leaf: []string{nginx(armor(bot)) + strings.Repeat("%0A", maxHeaderCertificateBytes/3)}, want: tooLarge},
		"RFC 9440, as many certificates as allowed": {format: "rfc9440", leaf: []string{sf(bot)}, chain: []string{strings.Repeat(sf(issuer)+",", 8) + sf(issuer)}, want: "bot", certs: 10},
		"RFC 9440, too many certificates":           {format: "rfc9440", leaf: []string{sf(bot)}, chain: []string{strings.Repeat(sf(issuer)+",", 5) + sf(issuer), strings.Repeat(sf(issuer)+",", 3) + sf(issuer)}, want: tooLarge},
		"RFC 9440, too many bytes":                  {format: "rfc9440", leaf: []string{sf(bot)}, chain: []string{strings.Repeat(" ", maxHeaderCertificateBytes)}, want: tooLarge},
		"RFC 9440, no leaf, too many bytes":         {format: "rfc9440", chain: []string{strings.Repeat(",", maxHeaderCertificateBytes+1)}, want: none},
		"RFC 9440, untrusted peer":                  {format: "rfc9440", peer: client, leaf: []string{sf(bot)}, chain: []string{sf(issuer)}, want: none},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.format == "" {
				tc.format = "pem"
			}
			if tc.peer == "" {
				tc.peer = lb
			}
			cfg := &config.Config{Server: config.ServerConfig{SPIFFEX509Enabled: true, SPIFFEX509Header: "Client-Cert",
				SPIFFEX509HeaderFormat: tc.format, SPIFFEX509TrustedProxies: []string{"10.1.0.0/16"}}}
			r := httptest.NewRequest(http.MethodPost, "/", nil)
			r.RemoteAddr = tc.peer
			for _, v := range tc.leaf {
				r.Header.Add("client-cert", v)
			}
			for _, v := range tc.chain {
				r.Header.Add("client-cert-chain", v)
			}
			// The load balancer has an SVID of its own.
			if tc.peer != client {
				r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{own}}
			}
			if tc.peer == "@" {
				r.TLS = nil
			}
			served := false
			withClientCertificates(cfg, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				served = true
				assert.Empty(t, r.Header.Values("Client-Cert"), "goes no further")
				if tc.format == "rfc9440" {
					assert.Empty(t, r.Header.Values("Client-Cert-Chain"))
				}
				chain := services.ClientCertificate(r.Context())
				err := services.UnreadableClientCertificate(r.Context())
				switch tc.want {
				case none:
					assert.Empty(t, chain)
					assert.NoError(t, err)
				case unreadable:
					assert.Empty(t, chain)
					assert.Error(t, err)
					assert.NotContains(t, fmt.Sprint(err), errHeaderTooLarge.Error())
				case tooLarge:
					assert.Empty(t, chain)
					assert.ErrorContains(t, err, errHeaderTooLarge.Error())
				default:
					assert.NoError(t, err)
					require.Len(t, chain, tc.certs)
					assert.Equal(t, "spiffe://example.org/"+tc.want, chain[0].URIs[0].String())
				}
			})).ServeHTTP(httptest.NewRecorder(), r)
			assert.True(t, served)
		})
	}

	// A client that connects itself, over the gateway's own mTLS listener.
	cfg := &config.Config{Server: config.ServerConfig{SPIFFEX509Enabled: true, SPIFFEX509Header: "Client-Cert", SPIFFEX509HeaderFormat: "pem", SPIFFEX509TrustedProxies: []string{"10.1.0.0/16"}}}
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.RemoteAddr, r.TLS = client, &tls.ConnectionState{PeerCertificates: []*x509.Certificate{bot}}
	r.Header.Set("Client-Cert", nginx(armor(own)))
	withClientCertificates(cfg, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		chain := services.ClientCertificate(r.Context())
		require.Len(t, chain, 1)
		assert.Equal(t, "spiffe://example.org/bot", chain[0].URIs[0].String())
	})).ServeHTTP(httptest.NewRecorder(), r)
}
