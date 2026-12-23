package server

import (
	"context"
	"crypto/x509"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
)

// tokensOnly is a validator without X.509-SVID support.
type tokensOnly struct{ tokenauth.Validator }

type withCertificates struct{ tokenauth.Validator }

func (withCertificates) ValidateCertificate(context.Context, []*x509.Certificate) (*tokenauth.Result, error) {
	return nil, nil
}

// A gateway that is to accept X.509-SVIDs and cannot check them does not
// start, and says why.
func TestCheckClientCertificates(t *testing.T) {
	registered := tokenauth.New()
	t.Cleanup(func() {
		tokenauth.Register(nil)
		if registered != nil {
			tokenauth.Register(func() tokenauth.Validator { return registered })
		}
	})
	on := &config.Config{Server: config.ServerConfig{SPIFFEX509Enabled: true}}

	tokenauth.Register(nil) // Community Edition
	assert.NoError(t, checkClientCertificates(&config.Config{}))
	_, err := New(on, nil, "test", "test", "test")
	require.ErrorIs(t, err, errNoCertificateValidator)
	assert.ErrorContains(t, err, "Enterprise Edition")

	tokenauth.Register(func() tokenauth.Validator { return tokensOnly{} })
	assert.ErrorIs(t, checkClientCertificates(on), errNoCertificateValidator)
	tokenauth.Register(func() tokenauth.Validator { return withCertificates{} })
	assert.NoError(t, checkClientCertificates(on))

	tokenauth.Register(nil)
	assert.ErrorIs(t, checkClientCertificates(&config.Config{Server: config.ServerConfig{SPIFFEX509Header: "Client-Cert"}}), errNoCertificateValidator)
}

// Off (the default), the listener asks for no certificate.
func TestNewHTTPServer_ClientCertificatesOff(t *testing.T) {
	assert.Nil(t, newHTTPServer(&config.Config{}, nil).TLSConfig)
}
