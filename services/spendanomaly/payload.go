package spendanomaly

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/google/uuid"
)

// costScale is the fixed-point scale of stored cost amounts (cost ×10000,
// as LLMChatRecord.Cost); events carry currency units.
const costScale = 10000

// emit writes the event for a change of anomaly a to the outbox, in the
// writer's transaction.
func (w *writer) emit(a *models.SpendAnomaly, topic string, change *EventChange, at time.Time) error {
	// A time-ordered id (UUIDv7, monotonic within the process) breaks ties
	// between events written at the same instant, so the publisher keeps
	// their order (created_at, event_id).
	u, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("event id for %s: %w", topic, err)
	}
	id := u.String()
	ev := w.s.payload(a, id, topic, change, at)
	body, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("encode %s: %w", topic, err)
	}
	row := models.SpendAnomalyOutbox{
		EventID:   id,
		AnomalyID: a.ID,
		Topic:     topic,
		Payload:   string(body),
		// The write time, not the run's instant (the harness evaluates
		// past instants): the publisher's order is the order of writes.
		CreatedAt: w.s.now().UTC(),
	}
	if err := w.tx.Create(&row).Error; err != nil {
		return fmt.Errorf("write %s to the outbox: %w", topic, err)
	}
	w.events++
	return nil
}

// payload builds the v1 event of anomaly a. Cost amounts leave the store's
// ×10000 unit here. It carries the anomaly's numbers, scope snapshots and
// links only: never prompt or response content or credentials (EC-36).
func (s *Store) payload(a *models.SpendAnomaly, eventID, topic string, change *EventChange, at time.Time) EventV1 {
	scale := 1.0
	if a.Metric == string(detect.MetricCost) {
		scale = 1.0 / costScale
	}
	ev := EventV1{
		SchemaVersion: SchemaVersion,
		EventID:       eventID,
		AnomalyID:     a.ID,
		Topic:         topic,
		OccurredAt:    at.UTC(),
		Type:          AnomalyType(a.Type),
		Status:        Status(a.Status),
		Scope: EventScope{
			Type:       ScopeType(a.ScopeType),
			ID:         a.ScopeID,
			Name:       a.ScopeName,
			ExternalID: a.ScopeExternalID,
		},
		Window: EventWindow{
			Granularity: Granularity(a.Granularity),
			Start:       a.WindowStart.UTC(),
			End:         a.WindowEnd.UTC(),
			EarlySignal: a.Type == models.SpendAnomalyTypeEarlySignal,
		},
		Metric:        Metric(a.Metric),
		Currency:      a.Currency,
		Expected:      a.Expected * scale,
		BandUpper:     a.BandUpper * scale,
		Actual:        a.Actual * scale,
		DeviationPct:  a.DeviationPct,
		NewActivity:   a.DeviationPct == nil,
		Excess:        a.Excess * scale,
		Severity:      Severity(a.Severity),
		Confidence:    Confidence(a.Confidence),
		Driver:        Driver(a.Driver),
		Contributors:  []EventContributor{},
		RelatedScopes: []RelatedScope{},
		Change:        change,
		Edition:       s.edition,
		URL:           anomalyURL(s.siteURL(), a.ID),
	}
	if a.Status == models.SpendAnomalyStatusResolved {
		ev.ResolveReason = ResolveReason(a.ResolveReason)
	}
	if a.Type == models.SpendAnomalyTypeEarlySignal {
		p := a.Projected * scale
		ev.Projected = &p
	}
	for _, c := range a.Contributors {
		if c.Dimension == DimProject || c.Dimension == DimAgentType {
			continue
		}
		ev.Contributors = append(ev.Contributors, EventContributor{Dimension: c.Dimension, Value: c.Value, Verification: c.Verification, Expected: c.Expected * scale, Actual: c.Actual * scale})
	}
	ev.RelatedScopes = append(ev.RelatedScopes, a.RelatedScopes...)
	if a.Budget != nil {
		ev.Budget = *a.Budget
	}
	return ev
}

// anomalyURL is the anomaly's admin page under SITE_URL, or "" when SITE_URL
// is not an absolute http(s) URL (as complianceEventURL).
func anomalyURL(site string, id uint) string {
	site = strings.TrimRight(site, "/")
	u, err := url.Parse(site)
	if site == "" || err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return site + "/admin/spend-anomalies/" + strconv.FormatUint(uint64(id), 10)
}
