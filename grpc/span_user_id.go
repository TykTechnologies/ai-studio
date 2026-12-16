package grpc

import (
	"encoding/base64"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/identityspan"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// spanUserIDPolicy is the user.id policy a snapshot gives edges for their
// live gateway spans (TAS-119): the hub's own, so an edge sends user.id
// exactly when and as the hub does. Enterprise only; a Community Edition
// hub sends none and its edges send no user.id. Raw needs nothing else.
// Hashed carries the hub's end-user pseudonym key (derived, never the
// root), encrypted with the microgateway key like LLM API keys; without one
// (agent tracing off, so the hub sends no hashed user.id either) or when
// it cannot be encrypted, the policy is left out, never sent in plaintext.
func (s *ControlServer) spanUserIDPolicy() *pb.SpanUserIDPolicy {
	if !config.IsEnterprise() {
		return nil
	}
	switch identityspan.UserIDMode() {
	case identityspan.UserIDModeRaw:
		return &pb.SpanUserIDPolicy{Mode: identityspan.UserIDModeRaw}
	case identityspan.UserIDModeHashed:
		key, ok := agenttrace.EdgeUserIDKey()
		if !ok {
			return nil
		}
		enc, err := s.encryptForMicrogateway(base64.StdEncoding.EncodeToString(key))
		if err != nil {
			logger.Log.Error().Err(err).Msg("Failed to encrypt the user.id pseudonym key - leaving it out of the snapshot")
			return nil
		}
		return &pb.SpanUserIDPolicy{Mode: identityspan.UserIDModeHashed, UserIdKeyEncrypted: enc}
	}
	return nil
}
