package agenttracing

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Links finds the agent traces of coding sessions, of their calls and of
// integrity alerts, and the other way round (TAS-156). It answers as Service
// does: ErrEnterpriseFeature in Community Edition, ErrDisabled while tracing is
// off, and only what the Viewer may see. The caller has checked the permissions
// for both.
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

// AlertTraces returns the trace step of each session of an integrity alert, by
// its place in sessions: the call recorded as having had the version, or why
// there is none. Sessions of Apps that the Viewer may not see are left out.
func (l Links) AlertTraces(ctx context.Context, v Viewer, sessions []models.IntegrityAlertSession) (map[int]CallTrace, error) {
	db, scope, err := l.open(ctx, v)
	if err != nil {
		return nil, err
	}
	type key struct {
		app  uint
		span string
	}
	var apps []uint
	var spans [][]byte
	for _, s := range sessions {
		if len(s.SpanID) > 0 && scope.Has(s.AppID) {
			apps, spans = append(apps, s.AppID), append(spans, s.SpanID)
		}
	}
	found := map[key]string{}
	if len(spans) > 0 {
		var rows []models.AgentTraceSpan
		if err := db.Select("app_id", "span_id", "session_id").Where("app_id IN ? AND span_id IN ?", apps, spans).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			found[key{r.AppID, string(r.SpanID)}] = r.SessionID
		}
	}
	out := make(map[int]CallTrace, len(sessions))
	for i, s := range sessions {
		if !scope.Has(s.AppID) {
			continue
		}
		session := found[key{s.AppID, string(s.SpanID)}]
		switch {
		case len(s.SpanID) == 0:
			out[i] = CallTrace{Missing: TraceNotTraced}
		case session != "":
			out[i] = CallTrace{SessionID: session, SpanID: hex.EncodeToString(s.SpanID)}
		case l.expired(s.SeenAt):
			out[i] = CallTrace{Missing: TraceExpired}
		default:
			out[i] = CallTrace{Missing: TraceUnavailable}
		}
	}
	return out, nil
}

// SpanAlerts returns the integrity alerts that have the span recorded for a
// session, the last seen first, and how many there are. Without alerts, the call
// can still have had a version with one: only one call of a session is recorded.
func (l Links) SpanAlerts(ctx context.Context, v Viewer, appID uint, spanID []byte, limit int) ([]models.IntegrityAlertView, int64, error) {
	db, scope, err := l.open(ctx, v)
	if err != nil {
		return nil, 0, err
	}
	if _, err := models.GetAgentTraceSpan(db, scope, appID, spanID); err != nil {
		return nil, 0, notFound(err)
	}
	return models.ListIntegrityAlerts(db, models.IntegrityAlertFilter{SpanAppID: appID, SpanID: spanID, NotWatched: true}, 0, limit)
}

// ToolStep is a span that stands for a tool call.
type ToolStep struct {
	ToolCallIDs []string // the vendor's
	// Session is the coding session of the model call that asked for the tool,
	// nil when it was not found. It is not looked for without ToolCallIDs.
	Session *models.SessionKey
}

// ToolStepSession returns a tool step with its coding session. Another span is a
// BadRequestError.
func (l Links) ToolStepSession(ctx context.Context, v Viewer, appID uint, spanID []byte) (ToolStep, error) {
	db, scope, err := l.open(ctx, v)
	if err != nil {
		return ToolStep{}, err
	}
	span, err := models.GetAgentTraceSpan(db, scope, appID, spanID)
	if err != nil {
		return ToolStep{}, notFound(err)
	}
	switch span.Kind {
	case "inferred_client_tool", string(agenttrace.KindToolCall), string(agenttrace.KindDatasourceCall):
	default:
		return ToolStep{}, BadRequest("The span is not a tool step")
	}
	step := ToolStep{ToolCallIDs: span.ToolCallIDs}
	if len(step.ToolCallIDs) > 0 {
		step.Session, err = askingSession(db, scope, span)
	}
	return step, err
}

// maxAttempts is how many usage records of a model call are looked at.
const maxAttempts = 100

// askingSession is the coding session of the model call that asked for a tool
// step, nil when there is none. The call is the step's parent, or the one it was
// caused by when its parent is another.
func askingSession(db *gorm.DB, scope models.AgentTraceAppScope, step *models.AgentTraceSpan) (*models.SessionKey, error) {
	var asked [][]byte
	if len(step.ParentSpanID) > 0 {
		asked = append(asked, step.ParentSpanID)
	}
	links, err := models.ListAgentTraceSpanLinks(db, step.AppID, [][]byte{step.SpanID}, false)
	if err != nil {
		return nil, err
	}
	for _, l := range links {
		if l.LinkType == "caused_by" {
			asked = append(asked, l.LinkedSpanID)
		}
	}
	for _, id := range asked {
		calls, err := models.SpanCalls(db, scope, step.AppID, id, maxAttempts)
		if err != nil {
			return nil, err
		}
		for i := len(calls) - 1; i >= 0; i-- { // the last attempt first
			if calls[i].WorkUnitID == nil {
				continue
			}
			var unit models.WorkUnit
			err := db.First(&unit, *calls[i].WorkUnitID).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue // deleted just now
			}
			if err != nil {
				return nil, err
			}
			return &models.SessionKey{AppID: unit.AppID, UserID: unit.UserID, SessionID: unit.ExternalKey}, nil
		}
	}
	return nil, nil
}

func notFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
}
