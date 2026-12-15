package models

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// purgeChunk bounds the span ids in one IN list.
const purgeChunk = 500

// PurgeAgentTraceSession deletes one session of one App and everything
// captured for it (spec §9.4 right to erasure): spans, links, payloads
// (content and previews), staged capture events of its spans, correlation
// keys, agents, the filter join rows, traces and the session row, and it
// blanks the bodies of the proxy logs of its calls. It returns the number of
// rows deleted.
//
// The deletes run one after another, children first and the session row
// last, so a purge that fails part-way leaves the session visible and can
// simply be run again. No transaction: a long one would hold locks on the
// trace tables, and every step is idempotent.
func PurgeAgentTraceSession(db *gorm.DB, appID uint, sessionID string) (int64, error) {
	var spanIDs [][]byte
	if err := db.Model(&AgentTraceSpan{}).Where("app_id = ? AND session_id = ?", appID, sessionID).
		Pluck("span_id", &spanIDs).Error; err != nil {
		return 0, err
	}
	var total int64
	del := func(q *gorm.DB, model any) error {
		res := q.Delete(model)
		total += res.RowsAffected
		return res.Error
	}
	for start := 0; start < len(spanIDs); start += purgeChunk {
		ids := spanIDs[start:min(start+purgeChunk, len(spanIDs))]
		steps := []struct {
			q     *gorm.DB
			model any
		}{
			{db.Where("app_id = ? AND (span_id IN ? OR linked_span_id IN ?)", appID, ids, ids), &AgentTraceSpanLink{}},
			{db.Where("app_id = ? AND span_id IN ?", appID, ids), &AgentTracePayload{}},
			{db.Where("app_id = ? AND span_id IN ?", appID, ids), &AgentTraceCaptureEvent{}},
			{db.Where("app_id = ? AND span_id IN ?", appID, ids), &AgentTraceCorrelationKey{}},
		}
		for _, s := range steps {
			if err := del(s.q, s.model); err != nil {
				return total, err
			}
		}
		// The gateway's own log of the same calls keeps their bodies (unless
		// the LLM does not log bodies); the erasure blanks them and keeps
		// the rows, which billing and analytics count (jyx.130).
		hexIDs := make([]string, len(ids))
		for i, id := range ids {
			hexIDs[i] = hex.EncodeToString(id)
		}
		if err := db.Model(&ProxyLog{}).Where("app_id = ? AND trace_span_id IN ?", appID, hexIDs).
			Updates(map[string]any{"request_body": "", "response_body": ""}).Error; err != nil {
			return total, err
		}
	}
	rest := []struct {
		q     *gorm.DB
		model any
	}{
		{db.Where("app_id = ? AND session_id = ?", appID, sessionID), &AgentTraceCorrelationKey{}},
		{db.Where("session_id = ?", sessionID), &AgentTraceAgent{}},
		{db.Where("session_id = ?", sessionID), &AgentTraceSessionModel{}},
		{db.Where("session_id = ?", sessionID), &AgentTraceSessionTool{}},
		{db.Where("session_id = ?", sessionID), &AgentTraceSessionAgent{}},
		{db.Where("app_id = ? AND session_id = ?", appID, sessionID), &AgentTraceSpan{}},
		{db.Where("app_id = ? AND session_id = ?", appID, sessionID), &AgentTraceTrace{}},
		{db.Where("app_id = ? AND id = ?", appID, sessionID), &AgentTraceSession{}},
	}
	for _, s := range rest {
		if err := del(s.q, s.model); err != nil {
			return total, err
		}
	}
	return total, nil
}

// AgentTraceSessionsOfEndUser returns the sessions in scope whose declared
// end user or on-behalf-of subject is endUser (exact match), or with a span
// on behalf of endUser, for a right-to-erasure purge. The subject is
// compared as stored, cut by BoundTraceIdentity.
func AgentTraceSessionsOfEndUser(db *gorm.DB, scope AgentTraceAppScope, endUser string) ([]AgentTraceSession, error) {
	var out []AgentTraceSession
	subject := BoundTraceIdentity(endUser)
	spans := scope.apply(db.Model(&AgentTraceSpan{}), "app_id").Select("session_id").
		Where("on_behalf_of = ?", subject)
	err := scope.apply(db.Model(&AgentTraceSession{}), "app_id").Select("id", "app_id").
		Where("end_user = ? OR on_behalf_of = ? OR id IN (?)", endUser, subject, spans).Find(&out).Error
	return out, err
}

// maxTraceIdentity is the width of the on_behalf_of and acting_agent trace
// columns. The assembler cuts every sized column to its size in bytes, so
// this is a byte count too.
const maxTraceIdentity = 255

// BoundTraceIdentity is how an on-behalf-of subject or acting agent is stored
// on agent trace sessions and spans. A token's subject has no length limit;
// a value over the column width keeps its first bytes (on a UTF-8 boundary)
// and ends in "~" and 16 hex digits of its SHA-256, so subjects that share
// the kept prefix stay distinct, and an erasure for the full subject, cut
// the same way, still matches. Invalid UTF-8 becomes U+FFFD and NUL bytes
// are dropped first, as Postgres refuses both in text.
func BoundTraceIdentity(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	if len(s) <= maxTraceIdentity {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	suffix := "~" + hex.EncodeToString(sum[:8])
	n := maxTraceIdentity - len(suffix)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + suffix
}
