package notifications_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/notifications"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
)

func TestHourlyCap(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	c := notifications.HourlyCap{PerHour: 2, Kind: "test", Type: "test", CountedType: "test_overflow", Prefix: "test",
		CountedTitle: "Counted", SummaryTitle: "More", SummaryText: "%d more since %s"}
	at := time.Date(2026, 12, 31, 9, 59, 0, 0, time.UTC)
	add := func(id string, user uint, typ string, at time.Time) {
		require.NoError(t, db.Create(&models.Notification{NotificationID: id, UserID: user, Type: typ, Title: id, SentAt: at}).Error)
	}
	add("test:a:1", 1, "test", at)
	add("test:b:1", 1, "test", at.Add(-time.Hour)) // the hour before
	add("test:c:2", 2, "test", at)
	add("test:d:2", 2, "test", at.Add(-time.Minute))
	add("other:e:2", 2, "other", at)
	require.NoError(t, db.Where("notification_id = ?", "test:d:2").Delete(&models.Notification{}).Error)
	sent := func(at time.Time) map[uint]int64 {
		got, err := c.Sent(db, []uint{1, 2, 3}, at)
		require.NoError(t, err)
		return got
	}
	assert.Equal(t, map[uint]int64{1: 1, 2: 2}, sent(at), "with those that the user deleted")

	inbox := func(user uint) (out []models.Notification) {
		require.NoError(t, db.Where("user_id = ?", user).Order("id").Find(&out).Error)
		return out
	}
	for i := 1; i <= 3; i++ {
		summary, err := c.Count(db, fmt.Sprintf("test:over%d:2", i), 2, at, "/page")
		require.NoError(t, err)
		if i == 1 {
			require.NotNil(t, summary)
			assert.Equal(t, models.Notification{NotificationID: "test_summary:2:2026123109", UserID: 2, Type: "test", Title: "More",
				Content: "1 more since 09:00", Link: "/page", SentAt: at}, *summary)
			assert.Len(t, inbox(2), 2, "the caller stores it")
			require.NoError(t, db.Create(summary).Error)
		} else {
			assert.Nil(t, summary, "it is there already")
		}
		got := inbox(2)
		require.Len(t, got, 3)
		assert.Equal(t, fmt.Sprintf("%d more since 09:00", i), got[2].Content)
		assert.False(t, got[2].Read, "news again")
		// Read or deleted, the next event brings it back.
		require.NoError(t, db.Model(&got[2]).Update("read", true).Error)
		if i == 2 {
			require.NoError(t, db.Delete(&got[2]).Error)
		}
	}
	assert.Equal(t, map[uint]int64{1: 1, 2: 2}, sent(at), "neither the summary nor what it counts is one of them")
	assert.Empty(t, sent(at.Add(time.Minute)), "the next hour starts anew")

	_, err := c.Count(db, "test:over1:2", 2, at, "/page")
	require.ErrorContains(t, err, "record test overflow for user 2", "an event counts once")
	assert.Contains(t, inbox(2)[2].Content, "3 more")
}
