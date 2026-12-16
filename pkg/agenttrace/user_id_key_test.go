package agenttrace

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
)

type userIDKeyExporter struct {
	StaticFingerprinter
	key []byte
}

func (u userIDKeyExporter) EdgeUserIDKey() []byte { return u.key }

// TAS-119: the end-user pseudonym is keyed, 128 bits of hex, stable, and in
// its own domain (not a plain HMAC of the id).
func TestPseudonymizeEndUser(t *testing.T) {
	key := bytes.Repeat([]byte{0x11}, 32)
	a := PseudonymizeEndUser(key, "alice")
	assert.Len(t, a, 32)
	assert.Equal(t, a, PseudonymizeEndUser(key, "alice"))
	assert.NotEqual(t, a, PseudonymizeEndUser(key, "bob"))
	assert.NotEqual(t, a, PseudonymizeEndUser(bytes.Repeat([]byte{0x22}, 32), "alice"))
	assert.Equal(t, "4bd285f7063a130418e142ca17cd2629", PseudonymizeEndUser(key, "alice"), "pinned: a change re-keys every user.id")
}

// The key goes to edges only from an exporting Fingerprinter (the
// Enterprise provider while tracing runs).
func TestEdgeUserIDKey(t *testing.T) {
	t.Cleanup(func() { SetFingerprinter(nil) })
	SetFingerprinter(nil)
	_, ok := EdgeUserIDKey()
	assert.False(t, ok, "tracing off")
	SetFingerprinter(StaticFingerprinter{ID: 1, Key: []byte("k")})
	_, ok = EdgeUserIDKey()
	assert.False(t, ok, "no exporter")
	SetFingerprinter(userIDKeyExporter{StaticFingerprinter{ID: 1, Key: []byte("k")}, nil})
	_, ok = EdgeUserIDKey()
	assert.False(t, ok, "empty key")
	key := bytes.Repeat([]byte{0x33}, 32)
	SetFingerprinter(userIDKeyExporter{StaticFingerprinter{ID: 1, Key: []byte("k")}, key})
	got, ok := EdgeUserIDKey()
	assert.True(t, ok)
	assert.Equal(t, key, got)
}
