package grpc

import (
	"bytes"
	"encoding/base64"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/identityspan"
)

// userIDKeyFingerprinter stands in for the Enterprise key provider, which
// also exports its end-user pseudonym key.
type userIDKeyFingerprinter struct {
	exportingFingerprinter
	userIDKey []byte
}

func (f userIDKeyFingerprinter) EdgeUserIDKey() []byte { return f.userIDKey }

// TAS-119: an Enterprise hub gives its edges its own user.id policy for
// live spans, so an edge sends user.id exactly when and as the hub does:
// raw whether or not agent tracing runs; hashed with the hub's pseudonym
// key (encrypted with the microgateway key, never in plaintext) only while
// tracing runs, as only then does the hub send a hashed one; off sends
// nothing. A Community Edition hub sends no policy in any mode.
func TestSnapshot_SpanUserIDPolicy(t *testing.T) {
	server, db := setupTestServer(t, nil)
	createTestLLMs(db, "")
	t.Cleanup(func() {
		agenttrace.SetFingerprinter(nil)
		identityspan.SetUserIDHasher(nil)
		identityspan.SetUserIDMode(identityspan.UserIDModeHashed)
	})
	userIDKey := bytes.Repeat([]byte{0x6B}, 32)
	tracingOn := func() {
		agenttrace.SetFingerprinter(userIDKeyFingerprinter{
			exportingFingerprinter{agenttrace.StaticFingerprinter{ID: 42, Key: bytes.Repeat([]byte{0xA7}, 32)}}, userIDKey})
		identityspan.SetUserIDHasher(func(id string) string { return agenttrace.PseudonymizeEndUser(userIDKey, id) })
	}
	tracingOff := func() {
		agenttrace.SetFingerprinter(nil)
		identityspan.SetUserIDHasher(nil)
	}

	// Raw with agent tracing off: the hub's own live spans carry the raw
	// subject, and so do its edges'.
	tracingOff()
	identityspan.SetUserIDMode(identityspan.UserIDModeRaw)
	hubValue, hubSends := identityspan.UserID("alice@example.com")
	raw, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	if !config.IsEnterprise() {
		assert.Nil(t, raw.SpanUserId, "Community Edition: no user.id on edges")
	} else {
		require.True(t, hubSends)
		assert.Equal(t, "alice@example.com", hubValue)
		require.NotNil(t, raw.SpanUserId)
		assert.Equal(t, "raw", raw.SpanUserId.Mode)
		assert.Empty(t, raw.SpanUserId.UserIdKeyEncrypted)
	}

	// Hashed with tracing off: the hub sends no user.id, nor do edges.
	identityspan.SetUserIDMode(identityspan.UserIDModeHashed)
	_, hubSends = identityspan.UserID("alice@example.com")
	require.False(t, hubSends)
	noKey, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.Nil(t, noKey.SpanUserId)

	// Hashed with tracing on: the hub's pseudonym key, encrypted.
	tracingOn()
	hashed, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	if !config.IsEnterprise() {
		assert.Nil(t, hashed.SpanUserId)
	} else {
		require.NotNil(t, hashed.SpanUserId)
		assert.Equal(t, "hashed", hashed.SpanUserId.Mode)
		got := decryptLikeMicrogateway(t, os.Getenv("MICROGATEWAY_ENCRYPTION_KEY"), hashed.SpanUserId.UserIdKeyEncrypted)
		assert.Equal(t, base64.StdEncoding.EncodeToString(userIDKey), got)
		wire, err := proto.Marshal(hashed)
		require.NoError(t, err)
		assert.False(t, bytes.Contains(wire, userIDKey), "raw key in snapshot")
		assert.NotContains(t, string(wire), base64.StdEncoding.EncodeToString(userIDKey))
		assert.NotEqual(t, noKey.Checksum, hashed.Checksum, "the policy counts in the checksum")
		assert.NotEqual(t, raw.Checksum, hashed.Checksum)
	}

	// Off: nothing, tracing or not.
	identityspan.SetUserIDMode(identityspan.UserIDModeOff)
	off, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.Nil(t, off.SpanUserId)
}
