package config

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/clientip"
)

// Formats of the client certificate header (SPIFFE_X509_HEADER_FORMAT).
const (
	SPIFFEX509HeaderPEM     = "pem"     // URL-encoded PEM: AWS ALB, nginx, Envoy
	SPIFFEX509HeaderRFC9440 = "rfc9440" // Client-Cert, and Client-Cert-Chain
)

var headerName = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")

// ownHeaders are request headers that the gateway, or HTTP itself, reads. The
// certificate header is removed from every request, so none of them can be it;
// nor can any X-Tyk- header.
var ownHeaders = map[string]bool{
	"Authorization": true, "Proxy-Authorization": true, "Dummy-Authorization": true, "X-Api-Key": true, "X-Goog-Api-Key": true, "Cookie": true,
	"Host": true, "Forwarded": true, "X-Forwarded-For": true, "X-Forwarded-Host": true, "X-Forwarded-Proto": true, "X-Forwarded-Port": true, "X-Real-Ip": true,
	"Content-Length": true, "Transfer-Encoding": true, "Content-Type": true, "Content-Encoding": true, "Connection": true, "Upgrade": true, "Te": true, "Trailer": true,
	"Accept": true, "Accept-Encoding": true, "Origin": true, "User-Agent": true, "Traceparent": true, "Tracestate": true, "Baggage": true,
}

func ownHeader(name string) bool {
	name = http.CanonicalHeaderKey(name)
	return ownHeaders[name] || strings.HasPrefix(name, "X-Tyk-")
}

func (c *Config) validateSPIFFEX509Header() error {
	s := c.Server
	if s.SPIFFEX509Header == "" {
		if len(s.SPIFFEX509TrustedProxies) > 0 {
			return errors.New("SPIFFE_X509_TRUSTED_PROXIES is set without SPIFFE_X509_HEADER: name the header they pass the client certificate in")
		}
		return nil
	}
	if !c.IsEdge() {
		return errors.New("SPIFFE_X509_HEADER needs a Microgateway managed by AI Studio (GATEWAY_MODE=edge): the SPIFFE trust domains and agents come from the control plane")
	}
	if !headerName.MatchString(s.SPIFFEX509Header) {
		return fmt.Errorf("SPIFFE_X509_HEADER %q is not a header name", s.SPIFFEX509Header)
	}
	if ownHeader(s.SPIFFEX509Header) || ownHeader(s.SPIFFEX509Header+"-Chain") {
		return fmt.Errorf("SPIFFE_X509_HEADER %q is a header the gateway itself uses: name another one", s.SPIFFEX509Header)
	}
	if f := s.SPIFFEX509HeaderFormat; f != SPIFFEX509HeaderPEM && f != SPIFFEX509HeaderRFC9440 {
		return fmt.Errorf("SPIFFE_X509_HEADER_FORMAT %q: use %s or %s", f, SPIFFEX509HeaderPEM, SPIFFEX509HeaderRFC9440)
	}
	trusted, err := s.TrustedProxyRanges()
	if err != nil {
		return err
	}
	if len(trusted) == 0 {
		return errors.New("SPIFFE_X509_HEADER needs SPIFFE_X509_TRUSTED_PROXIES: the addresses or CIDR ranges of the load balancers that set it; anybody else could claim any certificate")
	}
	return nil
}

// TrustedProxyRanges parses SPIFFEX509TrustedProxies. Whoever connects from
// one of them can claim any certificate it has a copy of, so ranges too wide to
// hold only load balancers are refused.
func (s ServerConfig) TrustedProxyRanges() ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, v := range s.SPIFFEX509TrustedProxies {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		p, err := clientip.ParseRange(v)
		if err != nil {
			return nil, fmt.Errorf("SPIFFE_X509_TRUSTED_PROXIES: %w; anyone in the range could claim any certificate, so name only the load balancers", err)
		}
		out = append(out, p)
	}
	return out, nil
}
