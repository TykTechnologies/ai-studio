package ociplugins

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A public key named in a plugin command must be a configured key ID: the
// env:, file: and path forms let the command pick its own trust anchor.
func TestCommandKeyID(t *testing.T) {
	cfg := &OCIConfig{DefaultPublicKeys: []string{"embedded:default", "file:/etc/keys/ops.pub"}}
	for _, ok := range []string{"embedded:default", "embedded:tyk", "1", "CI", "prod_2", "key-2", "file:/etc/keys/ops.pub"} {
		assert.NoError(t, CommandKeyID(cfg, ok), ok)
	}
	for _, bad := range []string{"env:HOME", "env:OCI_PLUGINS_PUBKEY_CI", "file:/tmp/attacker.pub", "/tmp/attacker.pub", "attacker.pem", "keys/x"} {
		err := CommandKeyID(cfg, bad)
		require.Error(t, err, bad)
		assert.Contains(t, err.Error(), "not a configured key ID", bad)
	}
	assert.Error(t, CommandKeyID(nil, "file:/etc/keys/ops.pub"), "with no configuration no file key is configured")
}

// FetchPlugin and GetPlugin refuse such a key before contacting the
// registry or the cache, with or without signature verification.
func TestFetchPlugin_CommandKeyRefused(t *testing.T) {
	client, puller, verifier, ref, _ := fetchFixture(t)
	params := &OCIPluginParams{Architecture: cacheTestArch, PublicKey: "file:/tmp/attacker.pub"}

	_, err := client.FetchPlugin(context.Background(), ref, params)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a configured key ID")
	_, err = client.GetPlugin(ref, params)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a configured key ID")
	assert.Zero(t, puller.pulls)
	assert.Zero(t, verifier.calls)

	_, err = client.FetchPlugin(context.Background(), ref, &OCIPluginParams{Architecture: cacheTestArch, PublicKey: "1"})
	require.NoError(t, err, "a numbered key is a configured key ID")
}

// A security service that cannot verify signatures (Community Edition)
// needs a digest; one that can still accepts tags.
func TestFetchPlugin_TagNeedsDigestWithoutVerification(t *testing.T) {
	client, puller, _, ref, params := fetchFixture(t)
	tagRef := &OCIReference{Registry: ref.Registry, Repository: ref.Repository, Tag: "1.0.0"}

	client.SetSecurityService(&nonVerifyingStub{})
	_, err := client.FetchPlugin(context.Background(), tagRef, params)
	var digestErr *ErrDigestRequired
	require.ErrorAs(t, err, &digestErr)
	assert.Zero(t, puller.pulls, "the registry is not contacted")
	_, err = client.FetchPlugin(context.Background(), ref, params)
	require.NoError(t, err, "a digest-pinned reference loads")

	client.SetSecurityService(&stubVerifier{})
	_, err = client.FetchPlugin(context.Background(), tagRef, params)
	assert.False(t, isDigestRequired(err), "a verifying service accepts a tag: %v", err)
}

func isDigestRequired(err error) bool {
	_, ok := err.(*ErrDigestRequired)
	return ok
}
