package services

import (
	"encoding/base64"
	"sync/atomic"

	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/identityspan"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/rs/zerolog/log"
)

// pendingSpanUserID is the user.id policy of the latest applied snapshot,
// installed again when the decryption key arrives (an edge applies its
// first snapshot before the service container exists), as the agent
// tracing key is.
var pendingSpanUserID atomic.Pointer[pb.SpanUserIDPolicy]

// installSpanUserID applies the user.id policy of an applied snapshot to
// the edge's live gateway spans (TAS-119): the hub's mode, and in hashed
// mode the hub's end-user pseudonym key, so an edge's user.id equals the
// hub's for the same user. The key is decrypted into memory only, never
// written to the edge database or logged. No policy (a Community Edition
// or older hub, or mode off) sends no user.id, and neither does a hashed
// one whose key cannot be decrypted: none rather than a wrong pseudonym.
func installSpanUserID(p *pb.SpanUserIDPolicy) {
	pendingSpanUserID.Store(p)
	off := func() {
		identityspan.SetUserIDHasher(nil)
		identityspan.SetUserIDMode(identityspan.UserIDModeOff)
	}
	switch p.GetMode() {
	case identityspan.UserIDModeRaw:
		identityspan.SetUserIDHasher(nil)
		identityspan.SetUserIDMode(identityspan.UserIDModeRaw)
		return
	case identityspan.UserIDModeHashed:
	default:
		off()
		return
	}
	h, _ := agentTracingKeyCrypto.Load().(cryptoHolder)
	if h.c == nil || p.GetUserIdKeyEncrypted() == "" {
		off()
		return
	}
	encoded, err := h.c.Decrypt(p.GetUserIdKeyEncrypted())
	if err != nil {
		log.Error().Err(err).Msg("Cannot decrypt the user.id pseudonym key in the configuration snapshot; live spans carry no user.id")
		off()
		return
	}
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(key) < 32 {
		log.Error().Msg("The user.id pseudonym key in the configuration snapshot is malformed; live spans carry no user.id")
		off()
		return
	}
	identityspan.SetUserIDHasher(func(id string) string { return agenttrace.PseudonymizeEndUser(key, id) })
	identityspan.SetUserIDMode(identityspan.UserIDModeHashed)
}
