// tests/helm_grpc_tls_test.go
//
// Edge gRPC runs over TLS by default (TAS-92 F3): AI Studio serves it with a
// generated certificate for its Service, the bundled edge trusts the
// generated CA, and plaintext needs explicit opt-ins. Skips when helm is
// missing.
package tests

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func envValue(t *testing.T, container map[string]any, name string) (string, bool) {
	t.Helper()
	env, _ := container["env"].([]any)
	for _, e := range env {
		m, _ := e.(map[string]any)
		if m["name"] == name {
			v, _ := m["value"].(string)
			return v, true
		}
	}
	return "", false
}

func secretVolume(t *testing.T, workload map[string]any, volume string) string {
	t.Helper()
	vols, _ := dig(t, workload, "spec", "template", "spec", "volumes").([]any)
	for _, v := range vols {
		m, _ := v.(map[string]any)
		if m["name"] == volume {
			name, _ := dig(t, m, "secret", "secretName").(string)
			return name
		}
	}
	return ""
}

func TestHelmGrpcTLSByDefault(t *testing.T) {
	out := helmTemplate(t)

	cm := renderedDoc(t, out, "ConfigMap", "test-midsommar-config")
	require.NotNil(t, cm)
	assert.Equal(t, "false", dig(t, cm, "data", "GRPC_TLS_INSECURE"))

	// The generated certificate is signed by the generated CA and names the
	// Service the bundled edge dials.
	sec := renderedDoc(t, out, "Secret", "test-midsommar-grpc-tls")
	require.NotNil(t, sec, "the chart generates the gRPC certificate")
	decode := func(key string) *x509.Certificate {
		raw, err := base64.StdEncoding.DecodeString(dig(t, sec, "data", key).(string))
		require.NoError(t, err)
		block, _ := pem.Decode(raw)
		require.NotNil(t, block, key)
		cert, err := x509.ParseCertificate(block.Bytes)
		require.NoError(t, err)
		return cert
	}
	ca, leaf := decode("ca.crt"), decode("tls.crt")
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	_, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "test-midsommar"})
	require.NoError(t, err)

	studio := renderedDoc(t, out, "Deployment", "test-midsommar")
	require.NotNil(t, studio)
	c := studioContainer(t, studio)
	certPath, ok := envValue(t, c, "GRPC_TLS_CERT_PATH")
	assert.True(t, ok)
	assert.Equal(t, "/opt/tyk-ai-studio/grpc-tls/tls.crt", certPath)
	assert.Equal(t, "test-midsommar-grpc-tls", secretVolume(t, studio, "grpc-tls"))

	edgeCM := renderedDoc(t, out, "ConfigMap", "test-microgateway-config")
	require.NotNil(t, edgeCM)
	assert.Equal(t, "true", dig(t, edgeCM, "data", "EDGE_TLS_ENABLED"))
	assert.Equal(t, "false", dig(t, edgeCM, "data", "EDGE_ALLOW_INSECURE"))
	edge := renderedDoc(t, out, "Deployment", "test-microgateway")
	require.NotNil(t, edge)
	containers, _ := dig(t, edge, "spec", "template", "spec", "containers").([]any)
	caPath, ok := envValue(t, containers[0].(map[string]any), "EDGE_TLS_CA_PATH")
	assert.True(t, ok)
	assert.Equal(t, "/opt/tyk-microgateway/grpc-ca/ca.crt", caPath)
	assert.Equal(t, "test-midsommar-grpc-tls", secretVolume(t, edge, "grpc-ca"))
}

func TestHelmGrpcPlaintextNeedsOptIn(t *testing.T) {
	out := helmTemplateExpectingError(t, "--set-string", "config.grpcTlsInsecure=true")
	assert.Contains(t, out, "config.allowInsecureGrpc=true")

	out = helmTemplateExpectingError(t, "--set-string", "config.grpcTlsInsecure=true", "--set", "config.allowInsecureGrpc=true")
	assert.Contains(t, out, "microgateway.config.tlsEnabled=false")

	out = helmTemplate(t, "--set-string", "config.grpcTlsInsecure=true", "--set", "config.allowInsecureGrpc=true",
		"--set-string", "microgateway.config.tlsEnabled=false", "--set-string", "microgateway.config.allowInsecure=true")
	assert.Nil(t, renderedDoc(t, out, "Secret", "test-midsommar-grpc-tls"), "no certificate without TLS")
	c := studioContainer(t, renderedDoc(t, out, "Deployment", "test-midsommar"))
	_, ok := envValue(t, c, "GRPC_TLS_CERT_PATH")
	assert.False(t, ok)
}

func TestHelmGrpcExistingSecret(t *testing.T) {
	out := helmTemplateExpectingError(t, "--set", "config.grpcTls.existingSecret=studio-grpc")
	assert.Contains(t, out, "microgateway.config.tlsCaSecret")

	out = helmTemplate(t, "--set", "config.grpcTls.existingSecret=studio-grpc", "--set", "microgateway.config.tlsCaSecret=corp-ca")
	assert.Nil(t, renderedDoc(t, out, "Secret", "test-midsommar-grpc-tls"), "nothing generated")
	assert.Equal(t, "studio-grpc", secretVolume(t, renderedDoc(t, out, "Deployment", "test-midsommar"), "grpc-tls"))
	assert.Equal(t, "corp-ca", secretVolume(t, renderedDoc(t, out, "Deployment", "test-microgateway"), "grpc-ca"))

	// An edge pointed at another control plane uses the system trust store.
	out = helmTemplate(t, "--set", "microgateway.config.controlEndpoint=hub.example.com:50051")
	assert.Equal(t, "", secretVolume(t, renderedDoc(t, out, "Deployment", "test-microgateway"), "grpc-ca"))
}

// With a name override the bundled edge needs an explicit endpoint
// (validateEdge), which still names this release's Service and its generated
// certificate: the chart asks for the CA rather than rendering an edge that
// fails x509 verification at runtime.
func TestHelmGrpcOwnServiceEndpointNeedsCA(t *testing.T) {
	out := helmTemplateExpectingError(t, "--set", "fullnameOverride=foo")
	assert.Contains(t, out, "microgateway.config.controlEndpoint=foo:50051")

	for _, endpoint := range []string{"microgateway.config.controlEndpoint=foo:50051", "microgateway.config.controlEndpoints[0]=foo.default.svc.cluster.local:50051"} {
		out = helmTemplateExpectingError(t, "--set", "fullnameOverride=foo", "--set", endpoint)
		assert.Contains(t, out, "microgateway.config.tlsCaSecret=foo-grpc-tls", endpoint)
	}

	out = helmTemplate(t, "--set", "fullnameOverride=foo", "--set", "microgateway.config.controlEndpoint=foo:50051",
		"--set", "microgateway.config.tlsCaSecret=foo-grpc-tls")
	require.NotNil(t, renderedDoc(t, out, "Secret", "foo-grpc-tls"))
	assert.Equal(t, "foo-grpc-tls", secretVolume(t, renderedDoc(t, out, "Deployment", "test-microgateway"), "grpc-ca"))
}
