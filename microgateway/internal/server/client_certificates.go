package server

import (
	"crypto/tls"
	"errors"
	"net/http"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
)

// X.509-SVIDs on the listener (TAS-84 znqr.65, SPIFFE_X509_ENABLED). The TLS
// handshake asks for a client certificate and goes on without one; crypto/tls
// has the client prove that it holds the private key of the one it sends.
// Whether the certificate is worth anything is decided at each request, by
// token auth (services.TokenAuthenticator.AuthenticateCertificate): against
// the bundles the gateway holds then, so neither a new bundle nor an ended
// access needs a new connection, and a refused client gets an HTTP answer.

// errNoCertificateValidator stops a gateway that is to accept X.509-SVIDs but
// cannot check them, rather than have it ignore every certificate.
var errNoCertificateValidator = errors.New("SPIFFE_X509_ENABLED and SPIFFE_X509_HEADER need the Enterprise Edition: this gateway has nothing to check X.509-SVIDs with; unset them, or run the Enterprise Microgateway")

// checkClientCertificates reports why this gateway cannot accept X.509-SVIDs
// although it is to.
func checkClientCertificates(cfg *config.Config) error {
	if !cfg.Server.SPIFFEX509Enabled && cfg.Server.SPIFFEX509Header == "" {
		return nil
	}
	if _, ok := tokenauth.New().(tokenauth.CertificateValidator); !ok {
		return errNoCertificateValidator
	}
	return nil
}

// clientCertificateTLS is the listener's TLS configuration, nil for the
// default one.
func clientCertificateTLS(cfg *config.Config) *tls.Config {
	if !cfg.Server.SPIFFEX509Enabled {
		return nil
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, ClientAuth: tls.RequestClientCert}
}

// withClientCertificates hands the client certificate, the connection's or
// the one in the trusted header, to token auth.
func withClientCertificates(cfg *config.Config, next http.Handler) http.Handler {
	if cfg.Server.SPIFFEX509Enabled {
		next = withConnectionCertificate(next)
	}
	if cfg.Server.SPIFFEX509Header != "" {
		next = withHeaderCertificate(cfg.Server, next)
	}
	return next
}

func withConnectionCertificate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil && !fromTrustedProxy(r) {
			r = r.WithContext(services.WithClientCertificate(r.Context(), r.TLS.PeerCertificates))
		}
		next.ServeHTTP(w, r)
	})
}
