package notifications

import (
	"fmt"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// HourlyCap limits how many notifications of one kind a user gets in a UTC
// hour. The events past it are counted in one more notification, the summary.
// Each event has a record of its own for each user, <Prefix>:<event>:<user>, so
// an event that comes again can be told by its record.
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

// Store stores n, the notification of an event for one user, or counts the event
// when n.UserID had the hour's already; link is the summary's. It returns the
// notification that is new, for an email: n, the summary, or nil if there is none,
// also when the event came again. All of it is one transaction that has the user's
// row locked, so replicas that publish at once keep to PerHour together, and an
// event is only recorded with what it adds.
func (c HourlyCap) Store(db *gorm.DB, n *models.Notification, link string) (created *models.Notification, err error) {
	err = db.Transaction(func(tx *gorm.DB) error {
		var locked []uint
		if err := tx.Model(&models.User{}).Clauses(clause.Locking{Strength: "NO KEY UPDATE"}).Where("id = ?", n.UserID).Pluck("id", &locked).Error; err != nil {
			return fmt.Errorf("lock user %d: %w", n.UserID, err)
		}
		// Unscoped: one that the user deleted, or that is only counted, is there too.
		var existing int64
		if err := tx.Unscoped().Model(&models.Notification{}).Where("notification_id = ?", n.NotificationID).Count(&existing).Error; err != nil {
			return fmt.Errorf("check %s notification: %w", c.Kind, err)
		}
		if len(locked) == 0 || existing > 0 {
			return nil // deleted meanwhile, or the event came again
		}
		sent, err := c.count(tx, n.UserID, c.Type, n.SentAt)
		if err != nil {
			return err
		}
		created = n
		if sent >= c.PerHour {
			if created, err = c.overflow(tx, n, link); err != nil || created == nil {
				return err
			}
		}
		if err := tx.Create(created).Error; err != nil {
			return fmt.Errorf("store %s notification: %w", c.Kind, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// count counts a user's records of events of typ in the hour of at, those deleted
// since included.
func (c HourlyCap) count(tx *gorm.DB, user uint, typ string, at time.Time) (n int64, err error) {
	hour := at.UTC().Truncate(time.Hour)
	if err := tx.Unscoped().Model(&models.Notification{}).
		Where("user_id = ? AND type = ? AND notification_id LIKE ? AND sent_at >= ? AND sent_at < ?", user, typ, c.Prefix+":%", hour, hour.Add(time.Hour)).
		Count(&n).Error; err != nil {
		return 0, fmt.Errorf("count %s notifications: %w", c.Kind, err)
	}
	return n, nil
}

// overflow counts the event of n in the summary of the hour. It records it as a
// hidden marker (deleted, so no inbox shows it), which keeps an event that comes
// again from counting twice, and sets the summary to the number of markers, unread
// again. The first time in the hour there is no summary yet, and overflow returns
// the one to store.
func (c HourlyCap) overflow(tx *gorm.DB, n *models.Notification, link string) (summary *models.Notification, err error) {
	at := n.SentAt.UTC()
	hour := at.Truncate(time.Hour)
	marker := models.Notification{
		NotificationID: n.NotificationID,
		UserID:         n.UserID,
		Type:           c.CountedType,
		Title:          c.CountedTitle,
		Read:           true,
		SentAt:         at,
		DeletedAt:      gorm.DeletedAt{Time: at, Valid: true},
	}
	if err := tx.Create(&marker).Error; err != nil {
		return nil, fmt.Errorf("record %s overflow: %w", c.Kind, err)
	}
	more, err := c.count(tx, n.UserID, c.CountedType, at)
	if err != nil {
		return nil, err
	}
	content := fmt.Sprintf(c.SummaryText, more, hour.Format("15:04"))
	sid := c.Prefix + "_summary:" + strconv.FormatUint(uint64(n.UserID), 10) + ":" + hour.Format("2006010215")
	res := tx.Unscoped().Model(&models.Notification{}).Where("notification_id = ?", sid).
		Updates(map[string]any{"content": content, "read": false, "deleted_at": nil})
	if res.Error != nil {
		return nil, fmt.Errorf("update %s summary: %w", c.Kind, res.Error)
	}
	if res.RowsAffected > 0 {
		return nil, nil
	}
	return &models.Notification{
		NotificationID: sid,
		UserID:         n.UserID,
		Type:           c.Type,
		Title:          c.SummaryTitle,
		Content:        content,
		Link:           link,
		SentAt:         at,
	}, nil
}
