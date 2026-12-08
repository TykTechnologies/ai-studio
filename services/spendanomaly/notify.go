package spendanomaly

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/TykTechnologies/midsommar/v2/templates"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog"
)

const (
	// notifyCapPerHour is how many spend anomaly notifications one user
	// receives per UTC hour; the rest are counted in one summary (EC-26).
	notifyCapPerHour = 10
	// notificationType is the Type of the notification records.
	notificationType = "spend_anomaly"
	// overflowType marks the hidden record of an event counted in a summary.
	overflowType = "spend_anomaly_overflow"
	// notificationTemplate is the body template in templates/.
	notificationTemplate = "spend_anomaly.tmpl"
	// emailQueueSize bounds the emails waiting for the email worker; past
	// it an email is dropped and logged.
	emailQueueSize = 256
	// emailSendTimeout is how long the worker waits for one email. The
	// mail library's own 10 s timeout does not cover the server's greeting,
	// so a server that accepts the connection and never greets would hold
	// the send forever; the worker gives up on it and goes on.
	emailSendTimeout = time.Minute
)

// Notifier records one notification for one user (services.
// NotificationService.SendOne): under exactly its NotificationID, nothing
// when that ID exists, and by email too unless skipEmail is set and the
// user has email delivery on. EmailOne emails a recorded notification to
// its user when they have email delivery on.
type Notifier interface {
	SendOne(n *models.Notification, skipEmail bool) error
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
// by a worker of its own from a bounded queue, so an SMTP server that is
// slow or never answers delays only the emails, never the events. When the
// queue is full the email is dropped and logged, as a failed send is. The
// worker waits emailSendTimeout for a send; past it the send is abandoned
// and logged, and while it is still running the emails taken from the
// queue are dropped, so at most one send is ever left behind.
type Notifications struct {
	db       *gorm.DB
	notifier Notifier
	// email is false without SMTP: notifications are in-app only (EC-24).
	email bool
	tmpl  *template.Template
	now   Clock
	// mail holds the emails for the worker (nil without SMTP); done stops
	// the worker.
	mail     chan *models.Notification
	done     chan struct{}
	stopOnce sync.Once
	// queued counts the queued emails not sent yet (tests wait on it).
	queued      sync.WaitGroup
	sendTimeout time.Duration
}

var _ Subscriber = (*Notifications)(nil)

// NewNotifications returns the notification subscriber; email is whether
// SMTP is configured. It fails when the body template does not parse (a
// deployment can replace templates/spend_anomaly.tmpl).
func NewNotifications(db *gorm.DB, notifier Notifier, email bool) (*Notifications, error) {
	return newNotifications(db, notifier, email, emailQueueSize, emailSendTimeout)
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
	n := &Notifications{db: db, notifier: notifier, email: email, tmpl: tmpl, now: time.Now, done: make(chan struct{}), sendTimeout: sendTimeout}
	if email {
		n.mail = make(chan *models.Notification, queue)
		go n.sendEmails()
	}
	return n, nil
}

// Stop stops the email worker; emails still queued are not sent. A send in
// progress, or abandoned, finishes on its own when the SMTP exchange ends.
func (n *Notifications) Stop() {
	n.stopOnce.Do(func() { close(n.done) })
}

func (n *Notifications) sendEmails() {
	// abandoned is closed when the send given up on ends (nil: none).
	var abandoned chan struct{}
	for {
		select {
		case <-n.done:
			return
		case m := <-n.mail:
			n.emailOne(m, &abandoned)
			n.queued.Done()
		}
	}
}

// emailOne sends m and waits sendTimeout for it, unless an abandoned send
// is still running: then m is dropped.
func (n *Notifications) emailOne(m *models.Notification, abandoned *chan struct{}) {
	warn := func() *zerolog.Event {
		return logger.Log.Warn().Str("notification_id", m.NotificationID).Uint("user_id", m.UserID)
	}
	if *abandoned != nil {
		select {
		case <-*abandoned:
			*abandoned = nil
		default:
			warn().Msg("Spend anomaly email dropped: an earlier send to the SMTP server has not finished")
			return
		}
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		if err := n.notifier.EmailOne(m); err != nil {
			logger.Log.Warn().Err(err).Str("notification_id", m.NotificationID).Msg("Spend anomaly email not sent")
		}
	}()
	timer := time.NewTimer(n.sendTimeout)
	defer timer.Stop()
	select {
	case <-finished:
	case <-timer.C:
		*abandoned = finished
		warn().Dur("timeout", n.sendTimeout).Msg("Spend anomaly email abandoned: the SMTP server did not answer in time")
	case <-n.done:
	}
}

// send records m in-app now and queues its email. SendOne records nothing
// when m's ID exists, and m's email would still be queued: the callers
// call send only for IDs they found unused (notify after Handle's
// existence check, the summary after its update found no row).
func (n *Notifications) send(m *models.Notification) error {
	if err := n.notifier.SendOne(m, true); err != nil {
		return err
	}
	if n.mail == nil {
		return nil
	}
	n.queued.Add(1)
	select {
	case n.mail <- m:
	default:
		n.queued.Done()
		logger.Log.Warn().Str("notification_id", m.NotificationID).Uint("user_id", m.UserID).
			Msg("Spend anomaly email dropped: the email queue is full (is the SMTP server answering?)")
	}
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
	hour := at.Truncate(time.Hour)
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
	sent, err := n.countHourByUser(ctx, users, notificationType, hour)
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
		if err := n.notify(ctx, ev, r, ids[i], sent[r.ID], bodies[r.IsAdmin], hour, at); err != nil {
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
func (n *Notifications) notify(ctx context.Context, ev EventV1, r recipient, id string, sent int64, body string, hour, at time.Time) error {
	if sent >= notifyCapPerHour {
		return n.overflow(ctx, r, id, hour, at)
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

// countHourByUser counts, per user, the users' cost_anomaly:<event_id>:<user_id>
// records of typ since hour, deleted ones included.
func (n *Notifications) countHourByUser(ctx context.Context, users []uint, typ string, hour time.Time) (map[uint]int64, error) {
	var rows []struct {
		UserID uint
		N      int64
	}
	if err := n.db.WithContext(ctx).Unscoped().Model(&models.Notification{}).Select("user_id, count(*) AS n").
		Where("user_id IN ? AND type = ? AND notification_id LIKE ? AND sent_at >= ?", users, typ, "cost_anomaly:%", hour).
		Group("user_id").Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("count spend anomaly notifications: %w", err)
	}
	out := make(map[uint]int64, len(rows))
	for _, r := range rows {
		out[r.UserID] = r.N
	}
	return out, nil
}

// countHour counts the user's cost_anomaly:<event_id>:<user_id> records of
// typ since hour, deleted ones included.
func (n *Notifications) countHour(ctx context.Context, userID uint, typ string, hour time.Time) (int64, error) {
	var count int64
	if err := n.db.WithContext(ctx).Unscoped().Model(&models.Notification{}).
		Where("user_id = ? AND type = ? AND notification_id LIKE ? AND sent_at >= ?", userID, typ, "cost_anomaly:%", hour).
		Count(&count).Error; err != nil {
		return 0, fmt.Errorf("count spend anomaly notifications: %w", err)
	}
	return count, nil
}

// overflow records the event under its ID as a hidden marker (deleted, so
// no inbox shows it), which keeps a republished event from counting twice,
// and sets r's summary for the hour to the number of markers: one
// cost_anomaly_summary:<user_id>:<YYYYMMDDHH> notification, "N more",
// created on the first and marked unread again on each (EC-26).
func (n *Notifications) overflow(ctx context.Context, r recipient, id string, hour, at time.Time) error {
	db := n.db.WithContext(ctx)
	marker := models.Notification{
		NotificationID: id,
		UserID:         r.ID,
		Type:           overflowType,
		Title:          "Spend anomaly (counted in the summary)",
		Read:           true,
		SentAt:         at,
		DeletedAt:      gorm.DeletedAt{Time: at, Valid: true},
	}
	if err := db.Create(&marker).Error; err != nil {
		return fmt.Errorf("record spend anomaly overflow for user %d: %w", r.ID, err)
	}
	more, err := n.countHour(ctx, r.ID, overflowType, hour)
	if err != nil {
		return err
	}
	content := fmt.Sprintf("%d more spend anomalies since %s UTC. Open the spend anomalies page to see them all.", more, hour.Format("15:04"))
	sid := "cost_anomaly_summary:" + strconv.FormatUint(uint64(r.ID), 10) + ":" + hour.Format("2006010215")
	res := db.Unscoped().Model(&models.Notification{}).Where("notification_id = ?", sid).
		Updates(map[string]any{"content": content, "read": false, "deleted_at": nil})
	if res.Error != nil {
		return fmt.Errorf("update spend anomaly summary: %w", res.Error)
	}
	if res.RowsAffected > 0 {
		return nil
	}
	if err := n.send(&models.Notification{
		NotificationID: sid,
		UserID:         r.ID,
		Type:           notificationType,
		Title:          "More spend anomalies",
		Content:        content,
		Link:           anomalyLink(r.IsAdmin, 0),
		SentAt:         at,
	}); err != nil {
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

	owners, err := n.owners(ctx, ev.Scope)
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

// owners are the user IDs that own the scope: the App's owner and its
// Team's owners, or the Team's owners. A deleted App or Team has none
// (EC-25: the administrators are still told).
func (n *Notifications) owners(ctx context.Context, scope EventScope) ([]uint, error) {
	db := n.db.WithContext(ctx)
	var ids []uint
	var team uint
	switch scope.Type {
	case ScopeApp:
		var app models.App
		err := db.Select("id", "user_id", "team_id").Take(&app, scope.ID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("load App %d: %w", scope.ID, err)
		}
		if app.UserID != 0 {
			ids = append(ids, app.UserID)
		}
		if app.TeamID != nil {
			team = *app.TeamID
		}
	case ScopeTeam:
		team = scope.ID
	}
	if team != 0 {
		var teamOwners []uint
		if err := db.Table("group_owners").
			Joins("JOIN groups ON groups.id = group_owners.group_id AND groups.deleted_at IS NULL").
			Where("group_owners.group_id = ?", team).
			Order("group_owners.user_id").
			Pluck("group_owners.user_id", &teamOwners).Error; err != nil {
			return nil, fmt.Errorf("load Team %d owners: %w", team, err)
		}
		ids = append(ids, teamOwners...)
	}
	return ids, nil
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

// amount formats a value of metric: cost is in units of 1/10000 of the
// currency, as on the records.
func amount(m Metric, v float64, currency string) string {
	switch m {
	case detect.MetricTokens:
		return strconv.FormatFloat(v, 'f', 0, 64) + " tokens"
	case detect.MetricRequests:
		return strconv.FormatFloat(v, 'f', 0, 64) + " requests"
	}
	return strconv.FormatFloat(v/10000, 'f', 2, 64) + " " + currency
}
