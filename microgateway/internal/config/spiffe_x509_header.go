package config

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

// Formats of the client certificate header (SPIFFE_X509_HEADER_FORMAT).
const (
	SPIFFEX509HeaderPEM     = "pem"     // URL-encoded PEM: AWS ALB, nginx, Envoy
	SPIFFEX509HeaderRFC9440 = "rfc9440" // Client-Cert, and Client-Cert-Chain
)

var headerName = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")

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

// TrustedProxyRanges parses SPIFFEX509TrustedProxies. A range of every
// address is refused: it would let any client claim any certificate.
func (s ServerConfig) TrustedProxyRanges() ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, v := range s.SPIFFEX509TrustedProxies {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		p, err := netip.ParsePrefix(v)
		if addr, aerr := netip.ParseAddr(v); aerr == nil {
			p, err = netip.PrefixFrom(addr, addr.BitLen()), nil
		}
		if err != nil || p.Addr().Is4In6() || p.Addr().Zone() != "" {
			return nil, fmt.Errorf("SPIFFE_X509_TRUSTED_PROXIES: %q is no IP address or CIDR range", v)
		}
		if p.Bits() == 0 {
			return nil, fmt.Errorf("SPIFFE_X509_TRUSTED_PROXIES: %q is every address, so any client could claim any certificate", v)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}
