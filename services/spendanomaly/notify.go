package spendanomaly

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/notifications"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/TykTechnologies/midsommar/v2/templates"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	// notifyCapPerHour is how many spend anomaly notifications one user
	// receives per UTC hour; the rest are counted in one summary (EC-26).
	notifyCapPerHour = 10
	// notificationType is the Type of the notification records.
	notificationType = "spend_anomaly"
	// notificationTemplate is the body template in templates/.
	notificationTemplate = "spend_anomaly.tmpl"
)

// hourlyCap counts a user's further anomalies in one summary (EC-26).
var hourlyCap = notifications.HourlyCap{
	PerHour:      notifyCapPerHour,
	Kind:         "spend anomaly",
	Type:         notificationType,
	CountedType:  "spend_anomaly_overflow",
	Prefix:       "cost_anomaly",
	CountedTitle: "Spend anomaly (counted in the summary)",
	SummaryTitle: "More spend anomalies",
	SummaryText:  "%d more spend anomalies since %s UTC. Open the spend anomalies page to see them all.",
}

// Notifier records one notification for one user (services.
// NotificationService.SendOne): under exactly its NotificationID, nothing
// when that ID exists (created is false), and by email too unless skipEmail
// is set and the user has email delivery on. EmailOne emails a recorded notification to
// its user when they have email delivery on.
type Notifier interface {
	SendOne(n *models.Notification, skipEmail bool) (created bool, err error)
	EmailOne(n *models.Notification) error
}

// Notifications is the notification subscriber. On cost.anomaly.opened,
// escalated and resolved it notifies the administrators (is_admin,
// notifications_enabled, enabled, not service accounts), the App's owner for
// an App, and the owners of the Team for a Team or an App in that Team, each
// once. The actor of a manual resolve is not told about it.
//
// Each notification is cost_anomaly:<event_id>:<user_id>, so a republished
// event notifies nobody twice and every notification traces to its event
// (AC7). Past notifyCapPerHour in a UTC hour, a user's further anomalies
// are counted in one cost_anomaly_summary:<user_id>:<YYYYMMDDHH>
// notification ("N more", EC-26).
//
// The in-app record is written on the publisher's path; the email is sent
// by an EmailQueue, so an SMTP server that is slow or never answers delays
// only the emails, never the events.
type Notifications struct {
	db       *gorm.DB
	notifier Notifier
	// email is false without SMTP: notifications are in-app only (EC-24).
	email bool
	tmpl  *template.Template
	now   Clock
	// mail sends the emails (nil without SMTP).
	mail *notifications.EmailQueue
}

var _ Subscriber = (*Notifications)(nil)

// NewNotifications returns the notification subscriber; email is whether
// SMTP is configured. It fails when the body template does not parse (a
// deployment can replace templates/spend_anomaly.tmpl).
func NewNotifications(db *gorm.DB, notifier Notifier, email bool) (*Notifications, error) {
	return newNotifications(db, notifier, email, notifications.EmailQueueSize, notifications.EmailSendTimeout)
}

func newNotifications(db *gorm.DB, notifier Notifier, email bool, queue int, sendTimeout time.Duration) (*Notifications, error) {
	src, err := templates.Read(notificationTemplate)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", notificationTemplate, err)
	}
	tmpl, err := template.New(notificationTemplate).Option("missingkey=error").Parse(string(src))
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", notificationTemplate, err)
	}
	n := &Notifications{db: db, notifier: notifier, email: email, tmpl: tmpl, now: time.Now}
	if email {
		n.mail = notifications.NewEmailQueue(queue, sendTimeout)
	}
	return n, nil
}

// Stop stops the email worker; emails still queued are not sent.
func (n *Notifications) Stop() {
	if n.mail != nil {
		n.mail.Stop()
	}
}

// send records m in-app now and queues its email; an ID that exists
// records and emails nothing.
func (n *Notifications) send(m *models.Notification) error {
	created, err := n.notifier.SendOne(m, true)
	if err != nil || !created || n.mail == nil {
		return err
	}
	n.mail.Add(m.NotificationID, m.UserID, func() error { return n.notifier.EmailOne(m) })
	return nil
}

// recipient is a user to notify; admins get admin links.
type recipient struct {
	ID      uint
	IsAdmin bool
}

// Handle implements Subscriber.
func (n *Notifications) Handle(ctx context.Context, ev EventV1) error {
	switch ev.Topic {
	case TopicOpened, TopicEscalated, TopicResolved:
	default:
		return nil
	}
	recipients, err := n.recipients(ctx, ev)
	if err != nil {
		return err
	}
	if len(recipients) == 0 {
		return nil
	}
	bodies := map[bool]string{}
	for _, admin := range []bool{true, false} {
		if bodies[admin], err = n.body(ev, admin); err != nil {
			return err
		}
	}
	at := n.now().UTC()
	ids := make([]string, len(recipients))
	users := make([]uint, len(recipients))
	for i, r := range recipients {
		ids[i], users[i] = notificationID(ev, r), r.ID
	}
	// The recipients' existing notifications of the event and their counts
	// this hour, in one query each rather than two per recipient.
	var existing []string
	if err := n.db.WithContext(ctx).Unscoped().Model(&models.Notification{}).
		Where("notification_id IN ?", ids).Pluck("notification_id", &existing).Error; err != nil {
		return fmt.Errorf("check spend anomaly notifications: %w", err)
	}
	sent, err := hourlyCap.Sent(n.db.WithContext(ctx), users, at)
	if err != nil {
		return err
	}
	for i, r := range recipients {
		if ev.Change != nil && ev.Change.ActorID == r.ID {
			continue
		}
		// Unscoped above: a notification the user deleted, and an overflow
		// marker, still hold their ID.
		if slices.Contains(existing, ids[i]) {
			continue
		}
		if err := n.notify(ctx, ev, r, ids[i], sent[r.ID], bodies[r.IsAdmin], at); err != nil {
			return err
		}
	}
	return nil
}

func notificationID(ev EventV1, r recipient) string {
	return "cost_anomaly:" + ev.EventID + ":" + strconv.FormatUint(uint64(r.ID), 10)
}

// notify sends r the event's notification id, or counts it in r's summary
// when r had already been sent the hour's cap.
func (n *Notifications) notify(ctx context.Context, ev EventV1, r recipient, id string, sent int64, body string, at time.Time) error {
	if sent >= hourlyCap.PerHour {
		return n.overflow(ctx, r, id, at)
	}
	err := n.send(&models.Notification{
		NotificationID: id,
		UserID:         r.ID,
		Type:           notificationType,
		Title:          title(ev),
		Content:        body,
		Link:           anomalyLink(r.IsAdmin, ev.AnomalyID),
		SentAt:         at,
	})
	if err != nil {
		return fmt.Errorf("notify user %d of spend anomaly event %s: %w", r.ID, ev.EventID, err)
	}
	return nil
}

// overflow counts the event in r's summary for the hour (EC-26).
func (n *Notifications) overflow(ctx context.Context, r recipient, id string, at time.Time) error {
	summary, err := hourlyCap.Count(n.db.WithContext(ctx), id, r.ID, at, anomalyLink(r.IsAdmin, 0))
	if err != nil || summary == nil {
		return err
	}
	if err := n.send(summary); err != nil {
		return fmt.Errorf("create spend anomaly summary for user %d: %w", r.ID, err)
	}
	return nil
}

// recipients lists who is told about ev: the administrators, then the
// scope's owners, each once.
func (n *Notifications) recipients(ctx context.Context, ev EventV1) ([]recipient, error) {
	db := n.db.WithContext(ctx)
	var admins []uint
	if err := db.Model(&models.User{}).
		Where("is_admin = ? AND notifications_enabled = ? AND disabled = ? AND account_type <> ?", true, true, false, models.AccountTypeService).
		Order("id").Pluck("id", &admins).Error; err != nil {
		return nil, fmt.Errorf("list administrators: %w", err)
	}
	out := make([]recipient, 0, len(admins))
	for _, id := range admins {
		out = append(out, recipient{ID: id, IsAdmin: true})
	}

	owners, err := ScopeOwners(ctx, n.db, Key{Type: ev.Scope.Type, ID: ev.Scope.ID})
	if err != nil {
		return nil, err
	}
	if len(owners) > 0 {
		var users []recipient
		if err := db.Model(&models.User{}).Select("id", "is_admin").
			Where("id IN ? AND disabled = ? AND account_type <> ?", owners, false, models.AccountTypeService).
			Order("id").Scan(&users).Error; err != nil {
			return nil, fmt.Errorf("load spend anomaly owners: %w", err)
		}
		for _, u := range users {
			if !slices.ContainsFunc(out, func(r recipient) bool { return r.ID == u.ID }) {
				out = append(out, u)
			}
		}
	}
	return out, nil
}

// anomalyLink is the in-app path of an anomaly (id 0: the list), on the
// admin page for administrators and in the portal for owners.
func anomalyLink(admin bool, id uint) string {
	base := "/portal/spend-anomalies"
	if admin {
		base = "/admin/spend-anomalies"
	}
	if id == 0 {
		return base
	}
	return base + "/" + strconv.FormatUint(uint64(id), 10)
}

// title is the notification title of ev.
func title(ev EventV1) string {
	verb := map[string]string{TopicOpened: "opened", TopicEscalated: "escalated", TopicResolved: "resolved"}[ev.Topic]
	return "Spend anomaly " + verb + ": " + scopeLabel(ev.Scope)
}

// body renders the notification content of ev. Owners get no admin URL.
func (n *Notifications) body(ev EventV1, admin bool) (string, error) {
	data := map[string]any{
		"Headline":   headline(ev),
		"Scope":      scopeLabel(ev.Scope),
		"Window":     windowLabel(ev.Window),
		"Resolved":   ev.Topic == TopicResolved,
		"Reason":     resolveLabel(ev),
		"Note":       "",
		"Actual":     amount(ev.Metric, ev.Actual, ev.Currency),
		"Projected":  "",
		"Expected":   amount(ev.Metric, ev.Expected, ev.Currency),
		"BandUpper":  amount(ev.Metric, ev.BandUpper, ev.Currency),
		"Severity":   string(ev.Severity),
		"Confidence": string(ev.Confidence),
		"Driver":     string(ev.Driver),
		"URL":        "",
	}
	if ev.Change != nil {
		data["Note"] = ev.Change.Reason
	}
	if ev.Projected != nil {
		data["Projected"] = amount(ev.Metric, *ev.Projected, ev.Currency)
	}
	if admin {
		data["URL"] = ev.URL
	}
	var b bytes.Buffer
	if err := n.tmpl.Execute(&b, data); err != nil {
		return "", fmt.Errorf("render %s: %w", notificationTemplate, err)
	}
	return strings.TrimSpace(b.String()), nil
}

func headline(ev EventV1) string {
	s := scopeLabel(ev.Scope)
	switch ev.Topic {
	case TopicEscalated:
		return s + " is spending even further above its usual range."
	case TopicResolved:
		return "The spend anomaly of " + s + " is resolved."
	}
	if ev.Window.EarlySignal {
		return s + " is on track to spend well above its usual range today."
	}
	return s + " spent well above its usual range."
}

func scopeLabel(s EventScope) string {
	kind := map[ScopeType]string{ScopeApp: "App", ScopeTeam: "Team", ScopeLLM: "LLM"}[s.Type]
	if kind == "" {
		return "The installation"
	}
	if s.Name == "" {
		return kind + " " + strconv.FormatUint(uint64(s.ID), 10)
	}
	return kind + " " + s.Name
}

func windowLabel(w EventWindow) string {
	if w.Granularity == detect.GranularityHour {
		return "the hour from " + w.Start.UTC().Format("2006-01-02 15:04") + " UTC"
	}
	if w.EarlySignal {
		return w.Start.UTC().Format("2006-01-02") + " (UTC), projected before the day ended"
	}
	return w.Start.UTC().Format("2006-01-02") + " (UTC)"
}

func resolveLabel(ev EventV1) string {
	switch ev.ResolveReason {
	case ResolveBackInBand:
		return "spend is back within its usual range"
	case ResolveProjectionNotMet:
		return "the day ended within its usual range"
	case ResolveManual:
		return "by an administrator"
	case ResolveScopeRemoved:
		return "the scope was deleted"
	case ResolveEditionChanged:
		return "Team anomalies need an Enterprise license"
	}
	return string(ev.ResolveReason)
}

// amount formats a value of metric as the event payload carries it: cost
// in currency units (Store.payload scales the records' ×10000 unit).
func amount(m Metric, v float64, currency string) string {
	switch m {
	case detect.MetricTokens:
		return strconv.FormatFloat(v, 'f', 0, 64) + " tokens"
	case detect.MetricRequests:
		return strconv.FormatFloat(v, 'f', 0, 64) + " requests"
	}
	return strconv.FormatFloat(v, 'f', 2, 64) + " " + currency
}
