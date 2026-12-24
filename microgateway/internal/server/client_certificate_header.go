package server

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
)

// The client certificate from a load balancer that ends the clients' mTLS
// connections (TAS-84 znqr.65, SPIFFE_X509_HEADER). The load balancer had the
// client prove that it holds the private key; the certificate itself is
// checked here as any other. So the header is worth as much as the peer that
// sent it: it is read from the configured addresses only.

type trustedProxyKey struct{}

// fromTrustedProxy reports whether r came through a load balancer whose header
// says what the client's certificate is. The connection's certificate is then
// the load balancer's own.
func fromTrustedProxy(r *http.Request) bool {
	return r.Context().Value(trustedProxyKey{}) != nil
}

// logTrustedHeader says at start whose header is believed.
func logTrustedHeader(cfg config.ServerConfig) {
	if cfg.SPIFFEX509Header == "" {
		return
	}
	trusted, _ := cfg.TrustedProxyRanges() // checked by Validate
	log.Info().Str("header", cfg.SPIFFEX509Header).Str("format", cfg.SPIFFEX509HeaderFormat).Interface("trusted_proxies", trusted).
		Msg("Client certificates are accepted in a request header from the trusted proxies; they must set or remove it on every request")
}

// withHeaderCertificate hands the certificate in the header to token auth, if
// a trusted proxy sent it. The header goes no further, whoever sent it. An
// empty one, or none, is a client without a certificate.
func withHeaderCertificate(cfg config.ServerConfig, next http.Handler) http.Handler {
	trusted, err := cfg.TrustedProxyRanges()
	if err != nil {
		trusted = nil // Validate refuses it; trust nobody
	}
	read, headers := certificatesFromPEM, []string{cfg.SPIFFEX509Header}
	if cfg.SPIFFEX509HeaderFormat == config.SPIFFEX509HeaderRFC9440 {
		read, headers = certificatesFromRFC9440, append(headers, cfg.SPIFFEX509Header+"-Chain")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := make([][]string, len(headers))
		for i, h := range headers {
			values[i] = r.Header.Values(h)
		}
		if isTrusted(trusted, r.RemoteAddr) {
			ctx := context.WithValue(r.Context(), trustedProxyKey{}, true)
			switch chain, err := read(values); {
			case err != nil:
				ctx = services.WithUnreadableClientCertificate(ctx, err)
			default:
				ctx = services.WithClientCertificate(ctx, chain)
			}
			r = r.WithContext(ctx)
		}
		for _, h := range headers {
			r.Header.Del(h)
		}
		next.ServeHTTP(w, r)
	})
}

func isTrusted(trusted []netip.Prefix, remoteAddr string) bool {
	peer, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return false
	}
	addr := peer.Addr().Unmap().WithZone("")
	for _, p := range trusted {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// A trusted proxy may pass on what the client wrote, such as the chain header.
// So what one request can make the gateway decode and parse is bounded, before
// it does either: leaf and chain together, as they came.
const (
	maxHeaderCertificates     = 10 // as many as the validator accepts in a chain
	maxHeaderCertificateBytes = 64 << 10
)

// Errors name no part of the header's value.
var (
	errHeaderTooLarge    = fmt.Errorf("the client certificate header has more than %d certificates or %d bytes", maxHeaderCertificates, maxHeaderCertificateBytes)
	errHeaderRepeated    = errors.New("the client certificate header is repeated: the load balancer must replace the client's own")
	errHeaderCertificate = errors.New("the client certificate header holds no certificate in the configured format")
)

// single is a header's only value, "" for none.
func single(values []string) (string, error) {
	switch len(values) {
	case 0:
		return "", nil
	case 1:
		return strings.TrimSpace(values[0]), nil
	}
	return "", errHeaderRepeated
}

// tooLarge reports whether the headers together are over the limit in bytes.
func tooLarge(values [][]string) bool {
	n := 0
	for _, header := range values {
		for _, v := range header {
			n += len(v)
		}
	}
	return n > maxHeaderCertificateBytes
}

// certificatesFromPEM reads URL-encoded PEM certificates, leaf first. AWS ALB
// leaves + unescaped, so + is not a space.
func certificatesFromPEM(values [][]string) ([]*x509.Certificate, error) {
	v, err := single(values[0])
	if err != nil || v == "" {
		return nil, err
	}
	if tooLarge(values) {
		return nil, errHeaderTooLarge
	}
	decoded, err := url.PathUnescape(v)
	if err != nil {
		return nil, errHeaderCertificate
	}
	blocks := strings.Count(decoded, "-----BEGIN")
	if blocks > maxHeaderCertificates {
		return nil, errHeaderTooLarge
	}
	var chain []*x509.Certificate
	for rest := []byte(strings.TrimSpace(decoded)); len(rest) > 0; {
		if !strings.HasPrefix(string(rest), "-----BEGIN CERTIFICATE-----") {
			return nil, errHeaderCertificate
		}
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil || block.Type != "CERTIFICATE" {
			return nil, errHeaderCertificate
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, errHeaderCertificate
		}
		chain = append(chain, cert)
		rest = []byte(strings.TrimSpace(string(rest)))
	}
	// pem.Decode skips a block it cannot read; the leaf must not be skipped.
	if len(chain) == 0 || len(chain) != blocks {
		return nil, errHeaderCertificate
	}
	return chain, nil
}

// certificatesFromRFC9440 reads the leaf from Client-Cert, a byte sequence,
// and the intermediates from Client-Cert-Chain, a list of them.
func certificatesFromRFC9440(values [][]string) ([]*x509.Certificate, error) {
	leaf, err := single(values[0])
	if err != nil || leaf == "" {
		return nil, err
	}
	if tooLarge(values) {
		return nil, errHeaderTooLarge
	}
	items := []string{leaf}
	if list := strings.Join(values[1], ","); strings.TrimSpace(list) != "" {
		if strings.Count(list, ",")+2 > maxHeaderCertificates { // the leaf, and one more than commas
			return nil, errHeaderTooLarge
		}
		items = append(items, strings.Split(list, ",")...)
	}
	chain := make([]*x509.Certificate, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if len(item) < 2 || item[0] != ':' || item[len(item)-1] != ':' {
			return nil, errHeaderCertificate
		}
		der, err := base64.StdEncoding.DecodeString(item[1 : len(item)-1])
		if err != nil {
			return nil, errHeaderCertificate
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, errHeaderCertificate
		}
		chain = append(chain, cert)
	}
	return chain, nil
}
