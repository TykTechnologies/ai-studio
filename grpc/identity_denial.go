package grpc

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// IdentityDenialRecorder writes identity refusals to the audit trail
// (services.IdentityDenialRecorder, TAS-119).
type IdentityDenialRecorder interface {
	RecordIdentityDenial(ctx context.Context, d identityaudit.Denial, edge *services.IdentityDenialEdge) error
}

// edgeDenialInterval is how often this replica records an edge's refusals of
// one kind, at most. It is a little under the edge's own interval, so
// reports sent on time are not held back by network jitter.
const edgeDenialInterval = identityaudit.Interval - 10*time.Second

// identityDenialTimeout bounds recording one report.
const identityDenialTimeout = 10 * time.Second

// SetIdentityDenialRecorder has this replica audit the refusals edges
// report. Without one reports are dropped, and logged with a count.
func (s *ControlServer) SetIdentityDenialRecorder(r IdentityDenialRecorder) {
	if r == nil {
		s.identityDenialRecorder.Store(nil)
		return
	}
	s.identityDenialRecorder.Store(&r)
}

// edgeIdentityDenials rate limits and records the reports of one connection.
// The edge is the connection's, never what a report says.
func (s *ControlServer) edgeIdentityDenials(edgeID, namespace string) *identityaudit.Reporter {
	edge := services.IdentityDenialEdge{EdgeID: edgeID, Namespace: namespace}
	return identityaudit.NewReporter(edgeDenialInterval, func(d identityaudit.Denial) error {
		rec := s.identityDenialRecorder.Load()
		if rec == nil {
			return errors.New("this control plane keeps no audit trail")
		}
		ctx, cancel := context.WithTimeout(context.Background(), identityDenialTimeout)
		defer cancel()
		return (*rec).RecordIdentityDenial(ctx, d, &edge)
	})
}

// handleIdentityDenialFrame records an edge's report of a refused request
// (eventbridge.IdentityDenialTopic). It is taken off the stream before the
// event bus. An unlicensed namespace's edges get no configuration, so their
// reports are dropped too.
func (s *ControlServer) handleIdentityDenialFrame(conn *EdgeInstanceConnection, payload []byte) {
	log := logger.Log.With().Str("edge_id", conn.EdgeID).Str("namespace", conn.Namespace).Logger()
	if !s.namespaceLicensed(conn.Namespace) {
		log.Warn().Msg("Identity refusal report from an edge in an unlicensed namespace; dropped")
		return
	}
	var d identityaudit.Denial
	if err := json.Unmarshal(payload, &d); err != nil || !identityaudit.Audited(d.Code) || d.Suppressed < 0 {
		log.Warn().Msg("Identity refusal report from an edge is not valid; dropped")
		return
	}
	conn.identityDenials.Report(d)
}
