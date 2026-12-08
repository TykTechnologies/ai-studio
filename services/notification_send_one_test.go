package services

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/notifications"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// SendOne stores the notification under exactly its ID, once, as plain
// text, and emails it unless asked not to.
func TestSendOne(t *testing.T) {
	db, _, admin, _, user := setupNotificationOptionsTest(t)
	mailer := notifications.NewTestMailer()
	ns := NewNotificationService(db, "test@example.com", "localhost", 25, "u", "p", mailer)

	n := &models.Notification{NotificationID: "cost_anomaly:e1:7", UserID: user.ID, Title: "Spend **anomaly**", Content: "App <b>bot</b>", Link: "/portal/x"}
	created, err := ns.SendOne(n, false)
	require.NoError(t, err)
	assert.True(t, created)
	again := &models.Notification{NotificationID: "cost_anomaly:e1:7", UserID: user.ID, Title: "other", Content: "other"}
	created, err = ns.SendOne(again, false)
	require.NoError(t, err)
	assert.False(t, created, "the ID exists")

	var rows []models.Notification
	require.NoError(t, db.Where("notification_id = ?", "cost_anomaly:e1:7").Find(&rows).Error)
	require.Len(t, rows, 1)
	assert.Equal(t, "Spend anomaly", rows[0].Title)
	assert.Equal(t, "App bot", rows[0].Content)
	assert.Equal(t, "/portal/x", rows[0].Link)
	assert.Len(t, mailer.GetEmails(), 1, "the duplicate sends nothing")

	created, err = ns.SendOne(&models.Notification{NotificationID: "cost_anomaly:e2:1", UserID: admin.ID, Title: "t", Content: "c"}, true)
	require.NoError(t, err)
	assert.True(t, created)
	assert.Len(t, mailer.GetEmails(), 1, "skipEmail records in-app only")
	var n2 int64
	require.NoError(t, db.Model(&models.Notification{}).Where("notification_id = ?", "cost_anomaly:e2:1").Count(&n2).Error)
	assert.Equal(t, int64(1), n2)

	// A deleted record still holds its ID.
	require.NoError(t, db.Where("notification_id = ?", "cost_anomaly:e2:1").Delete(&models.Notification{}).Error)
	created, err = ns.SendOne(&models.Notification{NotificationID: "cost_anomaly:e2:1", UserID: admin.ID, Title: "t", Content: "c"}, false)
	require.NoError(t, err)
	assert.False(t, created)
	assert.Len(t, mailer.GetEmails(), 1)

	// EmailOne emails a recorded notification, without recording anything.
	require.NoError(t, ns.EmailOne(&models.Notification{NotificationID: "cost_anomaly:e3:7", UserID: user.ID, Title: "t3", Content: "c3"}))
	require.Len(t, mailer.GetEmails(), 2)
	require.NoError(t, db.Model(&models.Notification{}).Where("notification_id = ?", "cost_anomaly:e3:7").Count(&n2).Error)
	assert.Zero(t, n2)
}
