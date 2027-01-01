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
	// of the hidden records: of the events that are only counted, and of how many
	// these are.
	Type, CountedType string
	// Prefix starts the NotificationID of an event's record. The summary's is
	// <Prefix>_summary:<user>:<YYYYMMDDHH>, that of the number of events in it
	// <Prefix>_count:<user>:<YYYYMMDDHH>.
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
		// With a number of counted events the user had the hour's, without counting.
		counted, err := c.counted(tx, n)
		if err != nil {
			return err
		}
		var sent int64
		if counted == 0 {
			if sent, err = c.count(tx, n.UserID, c.Type, n.SentAt); err != nil {
				return err
			}
		}
		created = n
		if counted > 0 || sent >= c.PerHour {
			if created, err = c.overflow(tx, n, link, counted); err != nil || created == nil {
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

// hourID is the NotificationID of a record of n's user and hour.
func (c HourlyCap) hourID(what string, n *models.Notification) string {
	return c.Prefix + "_" + what + ":" + strconv.FormatUint(uint64(n.UserID), 10) + ":" + n.SentAt.UTC().Format("2006010215")
}

// counted is how many events are in the summary of n's hour, 0 without one.
func (c HourlyCap) counted(tx *gorm.DB, n *models.Notification) (int64, error) {
	var number []string
	if err := tx.Unscoped().Model(&models.Notification{}).Where("notification_id = ?", c.hourID("count", n)).Pluck("content", &number).Error; err != nil {
		return 0, fmt.Errorf("read the number of %s notifications: %w", c.Kind, err)
	}
	if len(number) == 0 {
		return 0, nil
	}
	counted, err := strconv.ParseInt(number[0], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("read the number of %s notifications: %w", c.Kind, err)
	}
	return counted, nil
}

// hidden is a record that no inbox shows, because it is deleted.
func (c HourlyCap) hidden(id string, n *models.Notification, content string) *models.Notification {
	at := n.SentAt.UTC()
	return &models.Notification{
		NotificationID: id,
		UserID:         n.UserID,
		Type:           c.CountedType,
		Title:          c.CountedTitle,
		Content:        content,
		Read:           true,
		SentAt:         at,
		DeletedAt:      gorm.DeletedAt{Time: at, Valid: true},
	}
}

// overflow counts the event of n in the summary of the hour, which has counted
// events so far. A hidden record keeps an event that comes again from counting
// twice, and another one has the number, so that no event has to count the others.
// The summary gets the number and is unread again. The first time in the hour
// there is no summary yet, and overflow returns the one to store.
func (c HourlyCap) overflow(tx *gorm.DB, n *models.Notification, link string, counted int64) (summary *models.Notification, err error) {
	at := n.SentAt.UTC()
	hour := at.Truncate(time.Hour)
	if err := tx.Create(c.hidden(n.NotificationID, n, "")).Error; err != nil {
		return nil, fmt.Errorf("record %s overflow: %w", c.Kind, err)
	}
	more := counted + 1
	if counted > 0 {
		err = tx.Unscoped().Model(&models.Notification{}).Where("notification_id = ?", c.hourID("count", n)).Update("content", strconv.FormatInt(more, 10)).Error
	} else {
		// An older version counted the events of an hour without the number.
		if more, err = c.count(tx, n.UserID, c.CountedType, at); err != nil {
			return nil, err
		}
		err = tx.Create(c.hidden(c.hourID("count", n), n, strconv.FormatInt(more, 10))).Error
	}
	if err != nil {
		return nil, fmt.Errorf("store the number of %s notifications: %w", c.Kind, err)
	}
	content := fmt.Sprintf(c.SummaryText, more, hour.Format("15:04"))
	sid := c.hourID("summary", n)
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
