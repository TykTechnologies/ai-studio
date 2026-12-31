package notifications

import (
	"fmt"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// HourlyCap limits how many notifications of one kind a user gets in a UTC
// hour. The events past it are counted in one more notification, the summary.
// Each event has a record of its own for each user, <Prefix>:<event>:<user>, so
// an event that comes again can be told by its record. The caller looks for
// that, and stores and emails the notifications.
type HourlyCap struct {
	PerHour int64
	// Kind names the events in errors.
	Kind string
	// Type is the Type of the notifications and the summary, CountedType that
	// of the hidden records of events that are only counted.
	Type, CountedType string
	// Prefix starts the NotificationID of an event's record. The summary's is
	// <Prefix>_summary:<user>:<YYYYMMDDHH>.
	Prefix string
	// CountedTitle is the title of the hidden records.
	CountedTitle string
	// SummaryTitle and SummaryText are the summary's; SummaryText is a format
	// for the number of events and the time that the hour started.
	SummaryTitle, SummaryText string
}

// Sent is how many notifications each of the users got in the hour of at,
// those deleted since included.
func (c HourlyCap) Sent(db *gorm.DB, users []uint, at time.Time) (map[uint]int64, error) {
	return c.count(db, users, c.Type, at.UTC().Truncate(time.Hour))
}

// count counts the events' records of typ per user since hour, deleted ones
// included.
func (c HourlyCap) count(db *gorm.DB, users []uint, typ string, hour time.Time) (map[uint]int64, error) {
	var rows []struct {
		UserID uint
		N      int64
	}
	if err := db.Unscoped().Model(&models.Notification{}).Select("user_id, count(*) AS n").
		Where("user_id IN ? AND type = ? AND notification_id LIKE ? AND sent_at >= ?", users, typ, c.Prefix+":%", hour).
		Group("user_id").Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("count %s notifications: %w", c.Kind, err)
	}
	out := make(map[uint]int64, len(rows))
	for _, r := range rows {
		out[r.UserID] = r.N
	}
	return out, nil
}

// Count counts an event past the cap for user. It records it under id as a
// hidden marker (deleted, so no inbox shows it), which keeps an event that
// comes again from counting twice, and sets the hour's summary to the number
// of markers, unread again. The first time in the hour there is no summary yet,
// and Count returns the one to store.
func (c HourlyCap) Count(db *gorm.DB, id string, user uint, at time.Time, link string) (summary *models.Notification, err error) {
	at = at.UTC()
	hour := at.Truncate(time.Hour)
	marker := models.Notification{
		NotificationID: id,
		UserID:         user,
		Type:           c.CountedType,
		Title:          c.CountedTitle,
		Read:           true,
		SentAt:         at,
		DeletedAt:      gorm.DeletedAt{Time: at, Valid: true},
	}
	if err := db.Create(&marker).Error; err != nil {
		return nil, fmt.Errorf("record %s overflow for user %d: %w", c.Kind, user, err)
	}
	more, err := c.count(db, []uint{user}, c.CountedType, hour)
	if err != nil {
		return nil, err
	}
	content := fmt.Sprintf(c.SummaryText, more[user], hour.Format("15:04"))
	sid := c.Prefix + "_summary:" + strconv.FormatUint(uint64(user), 10) + ":" + hour.Format("2006010215")
	res := db.Unscoped().Model(&models.Notification{}).Where("notification_id = ?", sid).
		Updates(map[string]any{"content": content, "read": false, "deleted_at": nil})
	if res.Error != nil {
		return nil, fmt.Errorf("update %s summary: %w", c.Kind, res.Error)
	}
	if res.RowsAffected > 0 {
		return nil, nil
	}
	return &models.Notification{
		NotificationID: sid,
		UserID:         user,
		Type:           c.Type,
		Title:          c.SummaryTitle,
		Content:        content,
		Link:           link,
		SentAt:         at,
	}, nil
}
