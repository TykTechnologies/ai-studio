package studio

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentgovernance"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/agentintegrity"
)

// An alert's event tells the administrators and then goes on the bus.
func TestStartGovernanceEvents(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	bus := eventbridge.NewBus()
	require.NoError(t, db.Create(&models.User{Email: "admin@example.com", Name: "Admin", IsAdmin: true, NotificationsEnabled: true}).Error)
	now := time.Now().UTC()
	limit := &models.IntegrityAlertLimit{Kind: models.IntegrityToolDefinition, Namespace: "default", AppID: 3, Day: now, ActiveAt: now, Status: models.IntegrityAlertOpen, RaisedAt: &now, LeftOut: 1}
	require.NoError(t, agentintegrity.Record(db, models.IntegrityOpened{TooMany: []*models.IntegrityAlertLimit{limit}}, now))
	var row models.GovernanceOutbox
	require.NoError(t, db.Take(&row).Error)

	got := make(chan eventbridge.Event, 1)
	sub := bus.Subscribe(agentgovernance.TopicIntegrityAlertOpened, func(ev eventbridge.Event) { got <- ev })
	defer bus.Unsubscribe(sub)
	stop := startGovernanceEvents(db, bus, "node-1", nil)
	defer stop()
	select {
	case ev := <-got:
		assert.Equal(t, row.EventID, ev.ID)
	case <-time.After(20 * time.Second):
		t.Fatal("the event was not published")
	}
	var notified int64
	require.NoError(t, db.Model(&models.Notification{}).Where("type = ?", "integrity_alert").Count(&notified).Error)
	assert.EqualValues(t, 1, notified, "before the event went on the bus")
}
