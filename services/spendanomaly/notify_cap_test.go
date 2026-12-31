package spendanomaly

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/notifications"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Two replicas that publish events of their own at once keep to the hour's limit
// together, and the summary has all others.
func TestNotificationCap_TwoReplicas_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 20)
	p := seedPeople(t, db)
	for round := range 10 {
		at := t0.Add(time.Duration(round) * time.Hour)
		for _, err := range pgtest.Concurrently(2, func(replica int) error {
			n := testNotifications(t, db, notifications.NewTestMailer(), false, at)
			for k := range notifyCapPerHour + 3 {
				if err := n.Handle(context.Background(), appEvent(fmt.Sprintf("e-%d-%d-%d", round, replica, k), TopicOpened, p.app, "Support bot")); err != nil {
					return err
				}
			}
			return nil
		}) {
			require.NoError(t, err)
		}
		var rows []models.Notification
		require.NoError(t, db.Where("user_id = ? AND type = ? AND sent_at = ?", p.admin, notificationType, at).Order("id").Find(&rows).Error)
		require.Len(t, rows, notifyCapPerHour+1, "round %d", round)
		assert.Contains(t, rows[notifyCapPerHour].Content, fmt.Sprintf("%d more spend anomalies", notifyCapPerHour+6))
	}
}

// An event whose summary could not be stored is in it after the retry.
func TestNotificationCap_SummaryAfterFailure_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		p := seedPeople(t, db)
		n := testNotifications(t, db, notifications.NewTestMailer(), false, t0)
		for k := range notifyCapPerHour {
			require.NoError(t, n.Handle(context.Background(), appEvent(fmt.Sprint("e-", k), TopicOpened, p.app, "Support bot")))
		}
		fail := true
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("fail", func(tx *gorm.DB) {
			if row, ok := tx.Statement.Dest.(*models.Notification); ok && fail && row.Title == hourlyCap.SummaryTitle {
				_ = tx.AddError(errors.New("no database"))
			}
		}))
		last := appEvent("e-last", TopicOpened, p.app, "Support bot")
		require.ErrorContains(t, n.Handle(context.Background(), last), "no database")
		fail = false
		for range 2 {
			require.NoError(t, n.Handle(context.Background(), last))
			rows := notificationsFor(t, db, p.admin)
			require.Len(t, rows, notifyCapPerHour+1)
			assert.Contains(t, rows[notifyCapPerHour].Content, "1 more spend anomalies")
		}
	})
}
