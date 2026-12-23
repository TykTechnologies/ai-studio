package services

import (
	"context"
	"crypto/x509"

	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
)

type clientCertificateKey struct{}

type unreadableCertificateKey struct{}

// WithClientCertificate returns ctx with the certificate a request's client
// proved it holds, leaf first, then any intermediates. It is not verified yet
// (TokenAuthenticator.AuthenticateCertificate). One that claims no SPIFFE ID
// says nothing about a workload and is left out, as if none was sent.
func WithClientCertificate(ctx context.Context, chain []*x509.Certificate) context.Context {
	if len(chain) == 0 || !tokenauth.ClaimsSPIFFEID(chain[0]) {
		return ctx
	}
	return context.WithValue(ctx, clientCertificateKey{}, chain)
}

// ClientCertificate is the certificate WithClientCertificate put on ctx, or
// nil.
func ClientCertificate(ctx context.Context) []*x509.Certificate {
	chain, _ := ctx.Value(clientCertificateKey{}).([]*x509.Certificate)
	return chain
}

// WithUnreadableClientCertificate returns ctx for a request that came with a
// client certificate that cannot be read. Token auth refuses it as it refuses
// a certificate that fails its check.
func WithUnreadableClientCertificate(ctx context.Context, err error) context.Context {
	return context.WithValue(ctx, unreadableCertificateKey{}, err)
}

// UnreadableClientCertificate is the refusal of the certificate
// WithUnreadableClientCertificate put on ctx, or nil.
func UnreadableClientCertificate(ctx context.Context) error {
	err, _ := ctx.Value(unreadableCertificateKey{}).(error)
	if err == nil {
		return nil
	}
	return refuseWorkload(tokenauth.ReasonMalformedToken, err.Error())
}
