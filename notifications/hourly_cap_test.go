package notifications_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/notifications"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func TestHourlyCap(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	c := notifications.HourlyCap{PerHour: 2, Kind: "test", Type: "test", CountedType: "test_overflow", Prefix: "test",
		CountedTitle: "Counted", SummaryTitle: "More", SummaryText: "%d more since %s"}
	at := time.Date(2026, 12, 31, 9, 59, 0, 0, time.UTC)
	user := models.User{Email: "a@example.com", Name: "a"}
	require.NoError(t, db.Create(&user).Error)
	try := func(event string, at time.Time) (*models.Notification, error) {
		return c.Store(db, &models.Notification{NotificationID: fmt.Sprintf("test:%s:%d", event, user.ID), UserID: user.ID, Type: "test", Title: event, SentAt: at}, "/page")
	}
	store := func(event string, at time.Time) *models.Notification {
		t.Helper()
		n, err := try(event, at)
		require.NoError(t, err)
		return n
	}
	inbox := func() (out []models.Notification) {
		require.NoError(t, db.Where("user_id = ?", user.ID).Order("id").Find(&out).Error)
		return out
	}

	assert.Equal(t, "before", store("before", at.Add(-time.Hour)).Title)
	assert.Equal(t, "after", store("after", at.Add(time.Hour)).Title)
	assert.Equal(t, "a", store("a", at).Title)
	assert.Nil(t, store("a", at), "it came again")
	b := store("b", at)
	require.NoError(t, db.Delete(b).Error)
	assert.Nil(t, store("b", at), "also when the user deleted it")
	require.Len(t, inbox(), 3)

	// The event is not recorded when its summary is not stored: it would not be
	// counted when it comes again.
	fail := true
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("fail", func(tx *gorm.DB) {
		if n, ok := tx.Statement.Dest.(*models.Notification); ok && fail && n.Title == "More" {
			_ = tx.AddError(errors.New("no database"))
		}
	}))
	_, err := try("over1", at)
	require.ErrorContains(t, err, "no database")
	fail = false

	for i := 1; i <= 3; i++ {
		summary := store(fmt.Sprintf("over%d", i), at)
		got := inbox()
		require.Len(t, got, 4)
		if i == 1 {
			require.NotNil(t, summary, "the deleted one counts")
			assert.Equal(t, []any{fmt.Sprintf("test_summary:%d:2026123109", user.ID), "test", "More", "/page"}, []any{summary.NotificationID, summary.Type, summary.Title, summary.Link})
		} else {
			assert.Nil(t, summary, "it is there already")
		}
		assert.Equal(t, fmt.Sprintf("%d more since 09:00", i), got[3].Content)
		assert.False(t, got[3].Read, "news again")
		assert.Nil(t, store(fmt.Sprintf("over%d", i), at), "an event counts once")
		// Read or deleted, the next event brings it back.
		require.NoError(t, db.Model(&got[3]).Update("read", true).Error)
		if i == 2 {
			require.NoError(t, db.Delete(&got[3]).Error)
			// The number is stored: no event counts the ones before it.
			require.NoError(t, db.Unscoped().Where("notification_id = ?", fmt.Sprintf("test:over1:%d", user.ID)).Delete(&models.Notification{}).Error)
		}
	}
	assert.Contains(t, inbox()[3].Content, "3 more")
	assert.Equal(t, "after2", store("after2", at.Add(time.Hour)).Title, "the next hour has a count of its own")

	// An older version counted the first events of the hour, and stored no number.
	next := at.Add(time.Hour)
	require.NotNil(t, store("next1", next))
	require.NoError(t, db.Unscoped().Where("notification_id LIKE ?", "test_count:%").Delete(&models.Notification{}).Error)
	assert.Nil(t, store("next2", next))
	assert.Nil(t, store("next3", next))
	var summary models.Notification
	require.NoError(t, db.Where("notification_id = ?", fmt.Sprintf("test_summary:%d:2026123110", user.ID)).Take(&summary).Error)
	assert.Equal(t, "3 more since 10:00", summary.Content)

	require.NoError(t, db.Delete(&user).Error)
	assert.Nil(t, store("gone", at.Add(5*time.Hour)), "the user is deleted")
}
