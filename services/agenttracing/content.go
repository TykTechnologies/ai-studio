package agenttracing

import (
	"context"
	"errors"
)

// ErrAuditUnavailable: the audit record for a content access could not be
// written, so the content is not served (spec §9.2, fail closed). The API
// answers 503.
var ErrAuditUnavailable = errors.New("content access requires the audit trail: enable it (AUDIT_ENABLED) and check it is accepting records")

// ErrForbidden: the viewer lacks the permission for this operation on this
// App. The API answers 403 (or 404 where existence must not leak).
var ErrForbidden = errors.New("agent trace access denied")

// AccessMeta is the request context an audited access records (spec §9.2).
type AccessMeta struct {
	ClientIP  string
	UserAgent string
	RequestID string
	UserEmail string
	UserName  string
	// ActorType is the viewer's models.User.AuditActorType.
	ActorType string
}

// PayloadQuery selects one captured payload part of a span.
type PayloadQuery struct {
	Part string
	// MaxBytes caps the returned content (the UI's view cap applies too);
	// content over it comes back truncated, with state truncated.
	MaxBytes int
}

// ContentService is the content half of the API (spec §8, §9.2, §9.4):
// payload reads, purge and settings. Every content read writes an audit
// record before it returns content, whatever AUDIT_RECORD_READS says, and
// returns ErrAuditUnavailable when it cannot.
type ContentService interface {
	GetPayload(ctx context.Context, v Viewer, appID uint, spanID []byte, q PayloadQuery, m AccessMeta) (any, error)
	// PurgeSession deletes a session and everything captured for it.
	PurgeSession(ctx context.Context, v Viewer, sessionID string, m AccessMeta) (any, error)
	// PurgeEndUser deletes every call that declared an end user or was made
	// on their behalf (right to erasure); other people's calls in the same
	// session stay. The end user arrives in a request body, never a URL.
	PurgeEndUser(ctx context.Context, v Viewer, endUser string, m AccessMeta) (any, error)
	// GetConfig returns the effective tracing settings.
	GetConfig(ctx context.Context, v Viewer) (any, error)
}

// ToolInput is the captured input of a tool call.
type ToolInput struct {
	Content []byte
	// Truncated: Content is not all of it. Redacted: parts of it were replaced.
	Truncated, Redacted bool
}

// ToolInputReader is implemented by a Service that can read the inputs of many
// tool calls for a calculation.
type ToolInputReader interface {
	// ToolInputs calls each with the captured input of spans of an App, in any
	// order and not for a span without one. What it gets must not be kept. Like
	// every content read, it writes its audit records first, one for each session;
	// purpose is a part of them. Without spans it only says whether it could read.
	ToolInputs(ctx context.Context, v Viewer, appID uint, spanIDs [][]byte, purpose string, m AccessMeta, each func(spanID []byte, in ToolInput)) error
}

func (s communityService) GetPayload(context.Context, Viewer, uint, []byte, PayloadQuery, AccessMeta) (any, error) {
	return nil, s.err
}

func (s communityService) PurgeSession(context.Context, Viewer, string, AccessMeta) (any, error) {
	return nil, s.err
}

func (s communityService) PurgeEndUser(context.Context, Viewer, string, AccessMeta) (any, error) {
	return nil, s.err
}

func (s communityService) GetConfig(context.Context, Viewer) (any, error) { return nil, s.err }
