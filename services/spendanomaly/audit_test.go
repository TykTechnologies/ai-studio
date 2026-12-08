package spendanomaly

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingAudit keeps the records it is given; err makes Record fail.
type recordingAudit struct {
	audit.Service
	recs []*models.AuditRecord
	err  error
}

func (r *recordingAudit) Record(_ context.Context, rec *models.AuditRecord) error {
	r.recs = append(r.recs, rec)
	return r.err
}

// Every event is an audit record by the system actor; a status change
// carries its actor and reason in the Diff with the event_id.
func TestAuditSubscriber(t *testing.T) {
	trail := &recordingAudit{}
	a := &Audit{Service: func() audit.Service { return trail }, now: func() time.Time { return t0 }}
	ctx := context.Background()

	ev := appEvent("e-ack", TopicStatusChanged, 7, "Support bot")
	ev.Status = StatusAcknowledged
	ev.Change = &EventChange{Action: ActionAcknowledged, ActorID: 3, Reason: "looking"}
	require.NoError(t, a.Handle(ctx, ev))
	require.NoError(t, a.Handle(ctx, appEvent("e-open", TopicOpened, 7, "Support bot")))

	require.Len(t, trail.recs, 2)
	rec := trail.recs[0]
	assert.Equal(t, "spend-anomaly-e-ack", rec.RequestID)
	assert.Equal(t, t0, rec.Timestamp)
	assert.Equal(t, "system", rec.UserEmail)
	assert.Equal(t, "SYSTEM", rec.Method)
	assert.Equal(t, "Spend anomaly acknowledged", rec.Action)
	assert.Equal(t, "spend-anomaly/cost.anomaly.status_changed", rec.Route)
	assert.Equal(t, "spend_anomaly", rec.ResourceType)
	assert.Equal(t, "42", rec.ResourceID)
	assert.Equal(t, "App Support bot", rec.ResourceName)
	var diff map[string]any
	require.NoError(t, json.Unmarshal([]byte(rec.Diff), &diff))
	assert.Equal(t, map[string]any{"event_id": "e-ack", "actor": float64(3), "reason": "looking", "status": "acknowledged"}, diff)

	assert.Equal(t, "Spend anomaly opened", trail.recs[1].Action)
	require.NoError(t, json.Unmarshal([]byte(trail.recs[1].Diff), &diff))
	assert.Equal(t, float64(0), diff["actor"], "the system")

	// A refused record is dropped, not retried; no trail is no record.
	trail.err = errors.New("audit storage disabled")
	require.NoError(t, a.Handle(ctx, ev))
	require.NoError(t, (&Audit{Service: func() audit.Service { return nil }}).Handle(ctx, ev))
	require.NoError(t, (&Audit{}).Handle(ctx, ev))
}
