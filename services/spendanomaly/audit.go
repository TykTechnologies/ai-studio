package spendanomaly

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
)

// Audit is the audit subscriber: every spend anomaly event becomes an audit
// record by the system actor (Route spend-anomaly/<topic>, ResourceType
// spend_anomaly), with a Diff of {event_id, actor, reason, status}. The
// event_id in the Diff identifies a record written twice for a republished
// event (EC-27). The Community Edition trail records nothing.
//
// A record the trail refuses is logged and dropped, like the team budget
// alerts' records, rather than holding back the outbox: the trail can be
// switched off (audit.ErrDisabled).
type Audit struct {
	// Service returns the audit trail, or nil before the API attached it
	// (services.Service.Audit).
	Service func() audit.Service
	now     Clock
}

var _ Subscriber = (*Audit)(nil)

// Handle implements Subscriber.
func (a *Audit) Handle(ctx context.Context, ev EventV1) error {
	if a.Service == nil {
		return nil
	}
	svc := a.Service()
	if svc == nil {
		return nil
	}
	now := time.Now
	if a.now != nil {
		now = a.now
	}
	diff := map[string]any{"event_id": ev.EventID, "actor": uint(0), "reason": "", "status": ev.Status}
	if ev.Change != nil {
		diff["actor"], diff["reason"] = ev.Change.ActorID, ev.Change.Reason
	}
	id := strconv.FormatUint(uint64(ev.AnomalyID), 10)
	rec := &models.AuditRecord{
		RequestID:    "spend-anomaly-" + ev.EventID,
		Timestamp:    now().UTC(),
		UserEmail:    "system",
		UserName:     "Spend anomalies",
		UserAgent:    "tyk-ai-studio-spend-anomalies",
		Action:       auditAction(ev),
		Method:       "SYSTEM",
		URL:          "spend-anomaly://anomalies/" + id,
		Route:        "spend-anomaly/" + ev.Topic,
		Status:       200,
		ResourceType: "spend_anomaly",
		ResourceID:   id,
		ResourceName: scopeLabel(ev.Scope),
	}
	if b, err := json.Marshal(diff); err == nil {
		rec.Diff = models.RawJSON(b)
	}
	if err := svc.Record(ctx, rec); err != nil {
		logger.Log.Debug().Err(err).Str("event_id", ev.EventID).Msg("Spend anomaly audit record dropped")
	}
	return nil
}

// auditAction is the record's action: "Spend anomaly opened", or the
// status change ("Spend anomaly acknowledged").
func auditAction(ev EventV1) string {
	what := strings.TrimPrefix(ev.Topic, TopicPrefix)
	if ev.Topic == TopicStatusChanged && ev.Change != nil {
		what = string(ev.Change.Action)
	}
	return "Spend anomaly " + strings.ReplaceAll(what, "_", " ")
}
