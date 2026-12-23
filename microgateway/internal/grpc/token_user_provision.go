package grpc

import (
	"encoding/json"

	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

// userProvisionSendsMax bounds the provision requests being sent at once;
// more are dropped (the subject is asked for again after
// userProvisionInterval, and the client retries).
const userProvisionSendsMax = 4

// RequestUserProvision asks the control plane to provision a user for a
// verified token subject (tokenauth.UserProvisionTopic, TAS-84 znqr.27).
// The request carries the user's token, so it is written on the control
// stream directly and never published on this edge's event bus: gateway
// plugins subscribe to that bus (SubscribeAll included) and must never see
// a token. The hub takes the frame off its stream before its own bus. It
// does not block the request it is asked from: the send runs on its own
// goroutine, and a request that finds userProvisionSendsMax sends in
// flight, or no stream, is dropped. Neither the token nor the payload is
// logged.
func (c *SimpleEdgeClient) RequestUserProvision(req tokenauth.UserProvisionRequest) {
	payload, err := json.Marshal(req)
	if err != nil {
		log.Warn().Uint("issuer_id", req.IssuerID).Msg("Token user provisioning: request not encodable; not sent")
		return
	}
	select {
	case c.userProvisionSends <- struct{}{}:
	default:
		log.Warn().Uint("issuer_id", req.IssuerID).Msg("Token user provisioning: too many requests in flight; request dropped")
		return
	}
	if !c.goWork(func() {
		defer func() { <-c.userProvisionSends }()
		if err := c.sendUserProvision(payload); err != nil {
			log.Warn().Uint("issuer_id", req.IssuerID).Msg("Token user provisioning: could not send the request to the control plane")
		}
	}) {
		<-c.userProvisionSends // stopping
	}
}

// sendUserProvision writes a provision request frame on the control
// stream.
func (c *SimpleEdgeClient) sendUserProvision(payload []byte) error {
	return c.send(&pb.EdgeMessage{Message: &pb.EdgeMessage_Event{Event: &pb.EventFrame{
		Id:      uuid.NewString(),
		Topic:   tokenauth.UserProvisionTopic,
		Origin:  c.config.HubSpoke.EdgeID,
		Dir:     int32(eventbridge.DirUp),
		Payload: payload,
	}}})
}
