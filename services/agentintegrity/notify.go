package agentintegrity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/notifications"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentgovernance"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/templates"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

const (
	// capPerHour is how many of these notifications a user gets in a UTC hour. The
	// rest are counted in one more.
	capPerHour = 10
	// notificationType is the Type of the notifications, and countedType that of the
	// hidden records of events that are only counted.
	notificationType = "integrity_alert"
	countedType      = "integrity_alert_counted"
	bodyTemplate     = "integrity_alert.tmpl"
)

// Mailer emails a recorded notification to its user, if they want emails
// (services.NotificationService.EmailOne).
type Mailer interface {
	EmailOne(n *models.Notification) error
}

// Notifications tells the administrators about integrity alerts: users with
// IsAdmin who want notifications, whatever RBAC role others have. It is a handler of
// the governance outbox. Emails go through a queue of their own, so a mail server
// that hangs or fails is no matter for the event.
type Notifications struct {
	db   *gorm.DB
	tmpl *template.Template
	now  func() time.Time
	mail *notifications.EmailQueue // nil without email
	send Mailer
}

// NewNotifications returns the handler, without emails if mailer is nil. It fails
// when the template of the text, which a deployment can replace, does not parse.
func NewNotifications(db *gorm.DB, mailer Mailer) (*Notifications, error) {
	src, err := templates.Read(bodyTemplate)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", bodyTemplate, err)
	}
	tmpl, err := template.New(bodyTemplate).Option("missingkey=error").Parse(string(src))
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", bodyTemplate, err)
	}
	n := &Notifications{db: db, tmpl: tmpl, now: time.Now}
	if mailer != nil {
		n.send, n.mail = mailer, notifications.NewEmailQueue(notifications.EmailQueueSize, notifications.EmailSendTimeout)
	}
	return n, nil
}

// Stop stops the emails. Those still queued are not sent.
func (n *Notifications) Stop() {
	if n != nil && n.mail != nil {
		n.mail.Stop()
	}
}

// Handle is a governanceoutbox.Handler. An event that comes again notifies only
// whom it did not notify before.
func (n *Notifications) Handle(ctx context.Context, e eventbridge.Event) error {
	if e.Topic != agentgovernance.TopicIntegrityAlertOpened {
		return nil
	}
	var ev agentgovernance.IntegrityAlertV2
	if err := json.Unmarshal(e.Payload, &ev); err != nil {
		return fmt.Errorf("decode integrity alert event %s: %w", e.ID, err)
	}
	title, body, err := n.text(ev)
	if err != nil {
		return err
	}
	var admins []uint
	if err := n.db.WithContext(ctx).Model(&models.User{}).
		Where("is_admin = ? AND notifications_enabled = ? AND disabled = ? AND account_type <> ?", true, true, false, models.AccountTypeService).
		Order("id").Pluck("id", &admins).Error; err != nil {
		return fmt.Errorf("list administrators: %w", err)
	}
	var failed []error
	for _, id := range admins {
		m := &models.Notification{NotificationID: "integrity_alert:" + e.ID + ":" + strconv.FormatUint(uint64(id), 10),
			UserID: id, Type: notificationType, Title: title, Content: body, Link: link(ev.AlertID), SentAt: n.now().UTC()}
		created, err := n.notify(ctx, m)
		if err != nil {
			failed = append(failed, fmt.Errorf("notify user %d of integrity alert event %s: %w", id, e.ID, err))
			continue
		}
		if created != nil && n.mail != nil {
			n.mail.Add(created.NotificationID, created.UserID, func() error { return n.send.EmailOne(created) })
		}
	}
	return errors.Join(failed...)
}

// notify stores m, or counts it when its user had the hour's already. It returns
// the notification to email, if there is one. The user's row is locked, so two
// replicas do not count from the same number.
func (n *Notifications) notify(ctx context.Context, m *models.Notification) (email *models.Notification, err error) {
	hour := m.SentAt.Truncate(time.Hour)
	err = n.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var locked []uint
		if err := tx.Model(&models.User{}).Clauses(clause.Locking{Strength: "NO KEY UPDATE"}).Where("id = ?", m.UserID).Pluck("id", &locked).Error; err != nil {
			return err
		}
		if len(locked) == 0 {
			return nil // deleted meanwhile
		}
		insert := func(row *models.Notification) (created bool, err error) {
			res := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "notification_id"}}, DoNothing: true}).Create(row)
			return res.RowsAffected > 0, res.Error
		}
		had := func(typ string) (count int64, err error) {
			return count, tx.Unscoped().Model(&models.Notification{}).Where("user_id = ? AND type = ? AND sent_at >= ?", m.UserID, typ, hour).Count(&count).Error
		}
		sent, err := had(notificationType)
		if err != nil {
			return err
		}
		if sent < capPerHour {
			created, err := insert(m)
			if created {
				email = m
			}
			return err
		}
		// A deleted record, which no inbox shows, counts it once.
		counted := *m
		counted.Type, counted.Read, counted.DeletedAt = countedType, true, gorm.DeletedAt{Time: m.SentAt, Valid: true}
		created, err := insert(&counted)
		if err != nil || !created {
			return err
		}
		more, err := had(countedType)
		if err != nil {
			return err
		}
		summary := &models.Notification{NotificationID: "integrity_alert_summary:" + strconv.FormatUint(uint64(m.UserID), 10) + ":" + hour.Format("2006010215"),
			UserID: m.UserID, Type: countedType + "_summary", Title: "More integrity alerts", Link: page, SentAt: m.SentAt,
			Content: fmt.Sprintf("%d more integrity alerts of coding agents since %s UTC. Open the list to see them all.", more, hour.Format("15:04"))}
		if created, err = insert(summary); err != nil {
			return err
		}
		if created {
			email = summary
			return nil
		}
		return tx.Unscoped().Model(&models.Notification{}).Where("notification_id = ?", summary.NotificationID).
			Updates(map[string]any{"content": summary.Content, "read": false, "deleted_at": nil}).Error
	})
	if err != nil {
		return nil, err
	}
	return email, nil
}

// fact is a line of the text.
type fact struct{ Label, Value string }

// show is a name as a notification can have it, which is plain text. Each name is
// cleaned on its own, so that none can take a part of the text around it along.
func show(name string) string {
	if out := services.PlainText(agentgovernance.DisplayName(name)); out != "" || name == "" {
		return out
	}
	return "(a name of nothing but markup)"
}

// text is the title and the text about an event. All names go through show.
func (n *Notifications) text(ev agentgovernance.IntegrityAlertV2) (title, body string, err error) {
	file, hides := ev.Kind == string(models.IntegrityInstructionFile), contextledger.Hides(ev.Flags)
	tooMany := slices.Contains(ev.Flags, agentgovernance.FlagTooMany)
	var headline, advice string
	var facts []fact
	add := func(label, value string) {
		if value != "" {
			facts = append(facts, fact{label, value})
		}
	}
	switch {
	case tooMany:
		what := "tool definitions"
		if file {
			what = "instruction files"
		}
		title = fmt.Sprintf("Too many changed %s from App %d", what, ev.AppID)
		headline = fmt.Sprintf("App %d has more new or changed %s than one App can open alerts for in a day.", ev.AppID, what)
		if hides {
			headline += " Some of them hide text."
		}
		advice = "Further changes are counted and not listed one by one. Look into this App."
	case file:
		title = "Instruction file needs review: " + show(ev.Name)
		headline = "A coding agent was given an instruction file that needs an administrator's look."
		add("File", show(ev.Name))
		advice = "Approve this version if it is as it should be."
	default:
		tool := show(ev.Name)
		if ev.Name == "" {
			tool = "about the server"
		}
		title = "Tool definition needs review: " + tool
		headline = "A coding agent was given a tool definition that nobody approved."
		add("Tool", tool)
		add("MCP server", show(ev.Server))
		advice = "Approve this version if it is as it should be."
	}
	if hides && !tooMany {
		headline += " It has text that a reader does not see."
	}
	add("Agent type", show(ev.AgentType))
	add("Namespace", show(ev.Namespace))
	if ev.AppID != 0 && !tooMany {
		add("App", strconv.FormatUint(uint64(ev.AppID), 10))
	}
	var b bytes.Buffer
	if err := n.tmpl.Execute(&b, map[string]any{"Headline": headline, "Facts": facts, "Advice": advice, "URL": ev.URL}); err != nil {
		return "", "", fmt.Errorf("render %s: %w", bodyTemplate, err)
	}
	return title, strings.TrimSpace(b.String()), nil
}
