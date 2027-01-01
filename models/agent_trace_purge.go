package models

import (
	"encoding/hex"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// purgeChunk bounds the span ids in one IN list.
const purgeChunk = 500

// PurgeAgentTraceSession deletes one session of one App and everything
// captured for it (spec §9.4 right to erasure): spans, links, payloads
// (content and previews), staged capture events of its spans, correlation
// keys, agents, the filter join rows, traces, its place in integrity alerts,
// the working copy reported for it and the session row, and it blanks the
// bodies of the proxy logs of its calls. The alerts themselves stay. It returns
// the number of rows deleted.
//
// The deletes run one after another, children first and the session row
// last, so a purge that fails part-way leaves the session visible and can
// simply be run again. No transaction around them: a long one would hold
// locks on the trace tables, and every step is idempotent. Only the last step,
// the session row and its place in the chain, is one.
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
	// Alerts have the session by our id, or by the one the client declared while
	// its spans are there.
	names := []string{sessionID}
	var declared []string
	if err := db.Model(&AgentTraceSession{}).Where("app_id = ? AND id = ? AND external_id <> ''", appID, sessionID).
		Pluck("external_id", &declared).Error; err != nil {
		return 0, err
	}
	for _, id := range declared {
		names = append(names, BoundTraceIdentity(id))
	}
	for _, column := range []string{"trace_session", "session_id"} { // a query for each index
		if err := del(db.Where("app_id = ? AND "+column+" IN ?", appID, names), &IntegrityAlertSession{}); err != nil {
			return total, err
		}
	}
	reports, err := deleteSessionVCSReports(db, appID, names, spanIDs)
	total += reports
	if err != nil {
		return total, err
	}
	for start := 0; start < len(spanIDs); start += purgeChunk {
		ids := spanIDs[start:min(start+purgeChunk, len(spanIDs))]
		steps := []struct {
			q     *gorm.DB
			model any
		}{
			{db.Where("app_id = ? AND (span_id IN ? OR linked_span_id IN ?)", appID, ids, ids), &AgentTraceSpanLink{}},
			{db.Where("app_id = ? AND span_id IN ?", appID, ids), &IntegrityAlertSession{}},
			{db.Where("app_id = ? AND span_id IN ?", appID, ids), &AgentTraceCaptureEvent{}},
			{db.Where("app_id = ? AND span_id IN ?", appID, ids), &AgentTraceCorrelationKey{}},
		}
		for _, s := range steps {
			if err := del(s.q, s.model); err != nil {
				return total, err
			}
		}
	}
	n, err := PurgeAgentTraceContent(db, appID, spanIDs)
	total += n
	if err != nil {
		return total, err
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
	}
	for _, s := range rest {
		if err := del(s.q, s.model); err != nil {
			return total, err
		}
	}
	// The session that continues this one now continues the one before it: a
	// later erasure follows the chain (previous_session_id). That changes
	// together with the session row, so a purge that fails leaves the chain.
	var self []AgentTraceSession
	if err := db.Select("id", "previous_session_id").Where("app_id = ? AND id = ?", appID, sessionID).
		Find(&self).Error; err != nil || len(self) == 0 {
		return total, err
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&AgentTraceSession{}).Where("app_id = ? AND previous_session_id = ?", appID, sessionID).
			Update("previous_session_id", self[0].PreviousSessionID).Error; err != nil {
			return err
		}
		return tx.Where("app_id = ? AND id = ?", appID, sessionID).Delete(&AgentTraceSession{}).Error
	})
	if err != nil {
		return total, err
	}
	return total + 1, nil
}

// PurgeAgentTraceContent deletes the captured content of an App's spans: their
// payloads, and the bodies the gateway's own log of the same calls keeps
// (unless the LLM does not log bodies). The log rows stay, as billing and
// analytics count them (jyx.130); soft-deleted ones lose theirs too. Tool
// definitions no longer point to the spans, and alert sessions name the trace
// session: the caller can delete the spans next. It returns the number of
// payloads deleted.
// For spans that stay, the caller sets their content_state and strips their
// staged capture events.
func PurgeAgentTraceContent(db *gorm.DB, appID uint, spanIDs [][]byte) (int64, error) {
	var total int64
	for start := 0; start < len(spanIDs); start += purgeChunk {
		ids := spanIDs[start:min(start+purgeChunk, len(spanIDs))]
		res := db.Where("app_id = ? AND span_id IN ?", appID, ids).Delete(&AgentTracePayload{})
		total += res.RowsAffected
		if res.Error != nil {
			return total, res.Error
		}
		if err := db.Unscoped().Model(&ProxyLog{}).Where("app_id = ? AND trace_span_id IN ?", appID, hexSpanIDs(ids)).
			Updates(map[string]any{"request_body": "", "response_body": ""}).Error; err != nil {
			return total, err
		}
	}
	// Definitions and files first, as a stored batch locks them: the caller may be
	// in a transaction, and the other order can be a deadlock with that batch.
	if err := forgetIntegritySpans(db, appID, spanIDs); err != nil {
		return total, err
	}
	return total, linkIntegritySpans(db, appID, spanIDs)
}

// AgentTraceSpansWithContent returns which of an App's spans have captured
// content that PurgeAgentTraceContent deletes, as lowercase hex ids.
func AgentTraceSpansWithContent(db *gorm.DB, appID uint, spanIDs [][]byte) (map[string]bool, error) {
	out := map[string]bool{}
	for start := 0; start < len(spanIDs); start += purgeChunk {
		ids := spanIDs[start:min(start+purgeChunk, len(spanIDs))]
		var payloads [][]byte
		if err := db.Model(&AgentTracePayload{}).Where("app_id = ? AND span_id IN ?", appID, ids).
			Distinct().Pluck("span_id", &payloads).Error; err != nil {
			return nil, err
		}
		var logs []string
		if err := db.Unscoped().Model(&ProxyLog{}).Where("app_id = ? AND trace_span_id IN ? AND (request_body <> '' OR response_body <> '')",
			appID, hexSpanIDs(ids)).Pluck("trace_span_id", &logs).Error; err != nil {
			return nil, err
		}
		for _, id := range append(hexSpanIDs(payloads), logs...) {
			out[id] = true
		}
	}
	return out, nil
}

func hexSpanIDs(ids [][]byte) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = hex.EncodeToString(id)
	}
	return out
}

// AgentTraceSessionsOfEndUser returns the sessions in scope whose declared
// end user or on-behalf-of subject is endUser (exact match), or with a span
// that declared endUser or was made on their behalf, for a right-to-erasure
// purge. The subject, and a span's end user, are compared as stored, cut by
// BoundTraceIdentity. A session can hold other people's calls too. An empty
// endUser names nobody: no session.
func AgentTraceSessionsOfEndUser(db *gorm.DB, scope AgentTraceAppScope, endUser string) ([]AgentTraceSession, error) {
	var out []AgentTraceSession
	subject := BoundTraceIdentity(endUser)
	if subject == "" {
		return nil, nil // else every session that names nobody
	}
	onBehalf := scope.apply(db.Model(&AgentTraceSpan{}), "app_id").Select("session_id").
		Where("on_behalf_of = ?", subject)
	// Repeats the predicate of AgentTraceSpanEndUserIndex.
	declared := scope.apply(db.Model(&AgentTraceSpan{}), "app_id").Select("session_id").
		Where("end_user = ? AND end_user <> ''", subject)
	err := scope.apply(db.Model(&AgentTraceSession{}), "app_id").Select("id", "app_id").
		Where("end_user IN ? OR on_behalf_of = ? OR id IN (?) OR id IN (?)", []string{endUser, subject}, subject, onBehalf, declared).Find(&out).Error
	return out, err
}

// NamesEndUser reports whether the span declared endUser or was made on their
// behalf: AgentTraceSessionsOfEndUser's rule for one span. There is no query
// for a person's spans, as an erasure reads every span of such a session: the
// ones of others stay and make up its new totals, and events and tool calls
// that name nobody go with the call they belong to.
func (s *AgentTraceSpan) NamesEndUser(endUser string) bool {
	subject := BoundTraceIdentity(endUser)
	return subject != "" && (s.OnBehalfOf == subject || s.EndUser != nil && *s.EndUser == subject)
}

// BoundTraceIdentity is how an on-behalf-of subject or acting agent is stored
// on agent trace sessions and spans. A token's subject has no length limit;
// a value over the column width keeps its first bytes (on a UTF-8 boundary)
// and ends in "~" and 16 hex digits of its SHA-256, so subjects that share
// the kept prefix stay distinct, and an erasure for the full subject, cut
// the same way, still matches. Invalid UTF-8 becomes U+FFFD and NUL bytes
// are dropped first, as Postgres refuses both in text.
func BoundTraceIdentity(s string) string { return authidentity.BoundID(s) }
