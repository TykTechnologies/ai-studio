package services

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/identityspan"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

func resetSpanUserID(t *testing.T) {
	t.Cleanup(func() {
		pendingSpanUserID.Store(nil)
		identityspan.SetUserIDHasher(nil)
		identityspan.SetUserIDMode(identityspan.UserIDModeHashed)
	})
}

// TAS-119: an applied snapshot gives the edge's live spans the hub's
// user.id policy. Hashed: the hub's pseudonym for the same user. Raw: the
// subject, only when the hub sends raw. No policy (a Community Edition or
// older hub, or mode off): no user.id.
func TestEdgeSync_InstallsSpanUserID(t *testing.T) {
	setAgentTracingKeyCrypto(NewCryptoService(agentTracingTestEncKey))
	resetSpanUserID(t)
	db := setupEdgeSyncTestDB(t)
	sync := NewEdgeSyncService(db, "ns")
	snap := func(v string, p *pb.SpanUserIDPolicy) *pb.ConfigurationSnapshot {
		return &pb.ConfigurationSnapshot{Version: v, EdgeNamespace: "ns", SnapshotTime: timestamppb.Now(), SpanUserId: p}
	}
	key := bytes.Repeat([]byte{0x5A}, 32)

	require.NoError(t, sync.SyncConfiguration(snap("1", &pb.SpanUserIDPolicy{Mode: "hashed", UserIdKeyEncrypted: encryptedTracingKey(t, key)})))
	got, ok := identityspan.UserID("alice@example.com")
	require.True(t, ok, "hashed")
	assert.Equal(t, agenttrace.PseudonymizeEndUser(key, "alice@example.com"), got, "the hub's pseudonym")
	assert.NotContains(t, got, "alice")

	require.NoError(t, sync.SyncConfiguration(snap("2", &pb.SpanUserIDPolicy{Mode: "raw"})))
	got, ok = identityspan.UserID("alice@example.com")
	assert.True(t, ok)
	assert.Equal(t, "alice@example.com", got, "raw, as the hub sends it")

	require.NoError(t, sync.SyncConfiguration(snap("3", nil)))
	_, ok = identityspan.UserID("alice@example.com")
	assert.False(t, ok, "no policy: no user.id")
}

// A hashed policy whose key cannot be used sends no user.id, never a wrong
// pseudonym or the raw subject; one applied before the decryption key
// exists is installed when it arrives.
func TestInstallSpanUserID_FailsClosed(t *testing.T) {
	resetSpanUserID(t)
	key := bytes.Repeat([]byte{0x5A}, 32)
	good := &pb.SpanUserIDPolicy{Mode: "hashed", UserIdKeyEncrypted: encryptedTracingKey(t, key)}

	agentTracingKeyCrypto.Store(cryptoHolder{})
	installSpanUserID(good)
	_, ok := identityspan.UserID("u")
	assert.False(t, ok, "no decryption key yet")
	setAgentTracingKeyCrypto(NewCryptoService(agentTracingTestEncKey))
	got, ok := identityspan.UserID("u")
	assert.True(t, ok, "installed once the decryption key arrives")
	assert.Equal(t, agenttrace.PseudonymizeEndUser(key, "u"), got)

	for name, p := range map[string]*pb.SpanUserIDPolicy{
		"no key":        {Mode: "hashed"},
		"wrong enc key": {Mode: "hashed", UserIdKeyEncrypted: func() string { e, _ := NewCryptoService("fedcba9876543210fedcba9876543210").Encrypt("x"); return e }()},
		"short key":     {Mode: "hashed", UserIdKeyEncrypted: encryptedTracingKey(t, []byte("short"))},
		"unknown mode":  {Mode: "plain"},
		"off":           {Mode: "off"},
	} {
		installSpanUserID(good)
		installSpanUserID(p)
		_, ok := identityspan.UserID("u")
		assert.False(t, ok, name)
	}
}
