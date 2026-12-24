package grpc

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/TykTechnologies/midsommar/v2/pkg/warnlimit"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// IdentityDenialRecorder writes identity refusals to the audit trail
// (services.IdentityDenialRecorder, TAS-119).
type IdentityDenialRecorder interface {
	RecordIdentityDenial(ctx context.Context, d identityaudit.Denial, edge *services.IdentityDenialEdge) error
}

// denialsEarly is how much sooner than the edge reports refusals of one kind
// this replica records them (identityaudit.NewEdgeReporter).
const denialsEarly = 10 * time.Second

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
func (s *ControlServer) edgeIdentityDenials(edgeID, namespace string) *identityaudit.EdgeReporter {
	edge := services.IdentityDenialEdge{EdgeID: edgeID, Namespace: namespace}
	return identityaudit.NewEdgeReporter(denialsEarly, func(d identityaudit.Denial) error {
		rec := s.identityDenialRecorder.Load()
		if rec == nil {
			return errors.New("this control plane keeps no audit trail")
		}
		return (*rec).RecordIdentityDenial(context.Background(), d, &edge)
	})
}

const (
	// maxDenialFrames is how many reports a connection may send in an
	// identityaudit.Interval. An edge follows that many kinds of refusals at
	// once, and reports each once in that time, besides ignored hints: two
	// bursts of those, since the edge's interval begins at another time.
	maxDenialFrames = identityaudit.MaxKeys + 2*identityaudit.HintsPerInterval
	// maxDenialPayload bounds a report before it is decoded. An edge cuts the
	// texts first (services.BoundEdgeDenial), so its reports are smaller.
	maxDenialPayload = 16 << 10
	// unlicensedKept is how long a namespace counts as not licensed before
	// it is looked up again. It is short because a failed lookup gives the
	// same answer.
	unlicensedKept = 10 * time.Second
)

// denialIntake limits the work a connection's reports cause before they
// reach its Reporter. Only the connection's receive loop uses it.
type denialIntake struct {
	windowStart time.Time
	// frames counts the window's reports, and held those over the limit.
	frames, held int
	// licensed is whether the namespace was licensed at licensedAt.
	licensed   bool
	licensedAt time.Time
	warnings   warnlimit.Limiter
}

// admit counts a report, and tells whether to look at it.
func (i *denialIntake) admit(edgeID string, now time.Time) bool {
	if now.Sub(i.windowStart) >= identityaudit.Interval {
		i.logHeld(edgeID)
		i.windowStart, i.frames = now, 0
	}
	if i.frames >= maxDenialFrames {
		i.held++
		return false
	}
	i.frames++
	return true
}

// logHeld logs how many reports were over the limit since it last did.
func (i *denialIntake) logHeld(edgeID string) {
	if i.held > 0 {
		logger.Log.Warn().Str("edge_id", edgeID).Int("reports", i.held).
			Msg("An edge sent too many identity refusal reports; these were dropped and are not in the audit trail")
		i.held = 0
	}
}

// denialsLicensed reports whether conn's namespace is licensed. The answer
// is kept, a yes for an interval and a no for unlicensedKept: finding it out
// can read the database.
func (s *ControlServer) denialsLicensed(conn *EdgeInstanceConnection, now time.Time) bool {
	i := &conn.denialIntake
	kept := unlicensedKept
	if i.licensed {
		kept = identityaudit.Interval
	}
	if i.licensedAt.IsZero() || now.Sub(i.licensedAt) >= kept {
		i.licensed, i.licensedAt = s.namespaceLicensed(conn.Namespace), now
	}
	return i.licensed
}

// handleIdentityDenialFrame records an edge's report of a refused request
// (eventbridge.IdentityDenialTopic). It is taken off the stream before the
// event bus. An unlicensed namespace's edges get no configuration, so their
// reports are dropped too. It runs on the edge's receive loop, so what the
// edge sends is limited before anything is done with it.
func (s *ControlServer) handleIdentityDenialFrame(conn *EdgeInstanceConnection, payload []byte) {
	now := time.Now()
	if !conn.denialIntake.admit(conn.EdgeID, now) {
		return
	}
	drop := func(why string) {
		if conn.denialIntake.warnings.Allow(why) {
			logger.Log.Warn().Str("edge_id", conn.EdgeID).Str("namespace", conn.Namespace).Str("reason", why).
				Msg("Identity refusal report from an edge dropped")
		}
	}
	if len(payload) > maxDenialPayload {
		drop("the report is too large")
		return
	}
	if !s.denialsLicensed(conn, now) {
		drop("the namespace is not licensed")
		return
	}
	var d identityaudit.Denial
	if err := json.Unmarshal(payload, &d); err != nil || !services.BoundEdgeDenial(&d) {
		drop("the report is not valid")
		return
	}
	conn.identityDenials.Report(d)
}
