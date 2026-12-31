package agenttracing

import (
	"context"
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Links finds the agent traces of coding sessions and of their calls, and the
// other way round (TAS-156). It answers as Service does: ErrEnterpriseFeature in
// Community Edition, ErrDisabled while tracing is off, and only what the Viewer
// may see. The caller has checked the permissions for both.
type Links struct {
	DB      *gorm.DB
	Service Service
	// Retention is how long traces are kept, 0 when that is not known.
	Retention time.Duration
}

// TraceMissingReason says why a call or session has no link to a trace.
type TraceMissingReason string

const (
	TraceOff         TraceMissingReason = "tracing_off" // now, whatever it was then
	TraceNotTraced   TraceMissingReason = "not_traced"
	TraceExpired     TraceMissingReason = "expired"     // older than traces are kept
	TraceUnavailable TraceMissingReason = "unavailable" // not known, or not there yet
)

// open returns what the queries need, or the error that Service would answer.
func (l Links) open(ctx context.Context, v Viewer) (*gorm.DB, models.AgentTraceAppScope, error) {
	scope := models.AgentTraceAppScope{AllApps: v.AllApps, AppIDs: v.AppIDs}
	switch {
	case !l.Service.IsEnterpriseAvailable():
		return nil, scope, ErrEnterpriseFeature
	case !l.Service.Running():
		return nil, scope, ErrDisabled
	}
	return l.DB.WithContext(ctx), scope, nil
}

func (l Links) expired(at time.Time) bool {
	return l.Retention > 0 && at.Before(time.Now().Add(-l.Retention))
}

// CodingSessions returns a page of the coding sessions that made the calls of a
// trace session, and how many there are (models.TraceCodingSessions).
func (l Links) CodingSessions(ctx context.Context, v Viewer, sessionID string, offset, limit int) ([]models.TraceCodingSession, int64, error) {
	db, scope, err := l.open(ctx, v)
	if err != nil {
		return nil, 0, err
	}
	sess, err := models.GetAgentTraceSession(db, scope, sessionID)
	if err != nil {
		return nil, 0, notFound(err)
	}
	return models.TraceCodingSessions(db, scope, sess.AppID, sess.ID, offset, limit)
}

// SpanCalls returns the usage records of a span (models.SpanCalls).
func (l Links) SpanCalls(ctx context.Context, v Viewer, appID uint, spanID []byte, limit int) ([]models.SpanCall, error) {
	db, scope, err := l.open(ctx, v)
	if err != nil {
		return nil, err
	}
	if _, err := models.GetAgentTraceSpan(db, scope, appID, spanID); err != nil {
		return nil, notFound(err)
	}
	return models.SpanCalls(db, scope, appID, spanID, limit)
}

// SessionTraces returns a page of the trace sessions of a coding session, and
// how many there are (models.SessionTraces), or why there are none.
func (l Links) SessionTraces(ctx context.Context, v Viewer, workUnitID uint, offset, limit int) ([]models.SessionTrace, int64, TraceMissingReason, error) {
	db, scope, err := l.open(ctx, v)
	if errors.Is(err, ErrDisabled) {
		return nil, 0, TraceOff, nil
	}
	if err != nil {
		return nil, 0, "", err
	}
	rows, total, err := models.SessionTraces(db, scope, workUnitID, offset, limit)
	if err != nil || total > 0 {
		return rows, total, "", err
	}
	f, err := models.GetSessionTraceFacts(db, workUnitID)
	// The reason that all calls of the session share.
	switch {
	case err != nil:
		return nil, 0, "", err
	case f.Calls > 0 && f.Untraced == f.Calls:
		return nil, 0, TraceNotTraced, nil
	case f.Calls > 0 && f.Untraced == 0 && l.expired(f.LastCallAt):
		return nil, 0, TraceExpired, nil
	}
	return nil, 0, TraceUnavailable, nil
}

// CallTrace is the trace step of a call, or why it has none.
type CallTrace struct {
	SessionID, SpanID string
	Missing           TraceMissingReason
}

// CallTraces returns the trace of each call, given the calls' times by id.
func (l Links) CallTraces(ctx context.Context, v Viewer, calls map[uint]time.Time) (map[uint]CallTrace, error) {
	db, scope, err := l.open(ctx, v)
	if err != nil {
		return nil, err
	}
	ids := make([]uint, 0, len(calls))
	for id := range calls {
		ids = append(ids, id)
	}
	found, err := models.CallTraces(db, scope, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uint]CallTrace, len(calls))
	for id, at := range calls {
		switch tr := found[id]; {
		case tr.SpanID != "":
			out[id] = CallTrace{SessionID: tr.SessionID, SpanID: tr.SpanID}
		case tr.Untraced:
			out[id] = CallTrace{Missing: TraceNotTraced}
		case l.expired(at):
			out[id] = CallTrace{Missing: TraceExpired}
		default:
			out[id] = CallTrace{Missing: TraceUnavailable}
		}
	}
	return out, nil
}

func notFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
}
