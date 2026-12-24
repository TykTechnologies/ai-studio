package agenttrace

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// endUserDomain is prefixed to an end user's id before it is keyed, so end
// user pseudonyms never match those of other domains (Studio users,
// session ids) under the same key.
const endUserDomain = "end-user\x00"

// endUserPseudonymHexLen is the length of an end-user pseudonym: 128 bits.
const endUserPseudonymHexLen = 32

// PseudonymizeEndUser is the pseudonym of an end user's id under key (the
// export user-id key the Enterprise key provider derives): HMAC-SHA-256 of
// the end-user domain and the id, hex, cut to 128 bits. The hub's
// agent-trace export, the hub's live spans and its edges' live spans all
// compute it here, so the same user has the same pseudonym on each.
func PseudonymizeEndUser(key []byte, id string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(endUserDomain))
	mac.Write([]byte(id))
	return hex.EncodeToString(mac.Sum(nil))[:endUserPseudonymHexLen]
}

// EdgeUserIDKeyExporter is implemented by the hub's Fingerprinter (the
// Enterprise key provider): the key of its end-user pseudonyms, which the
// config snapshot sends to edges for user.id on their live spans (TAS-119).
// It is derived from the root key, never the root.
type EdgeUserIDKeyExporter interface {
	EdgeUserIDKey() []byte
}

// EdgeUserIDKey returns the end-user pseudonym key the installed
// Fingerprinter hands to edges; ok is false when tracing is not running on
// this node or the Fingerprinter exports none.
func EdgeUserIDKey() (key []byte, ok bool) {
	e, isExporter := CurrentFingerprinter().(EdgeUserIDKeyExporter)
	if !isExporter {
		return nil, false
	}
	key = e.EdgeUserIDKey()
	return key, len(key) > 0
}
