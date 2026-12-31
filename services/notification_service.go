package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/notifications"
	"github.com/TykTechnologies/midsommar/v2/templates"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// NotificationService handles notification creation, storage, and delivery
type NotificationService struct {
	db          *gorm.DB
	fromEmail   string
	smtpHost    string
	smtpPort    int
	smtpUser    string
	smtpPass    string
	mailer      notifications.Mailer // Optional mailer for testing
	mailService *notifications.MailService
	// For testing purposes
	notifications []models.Notification
	mu            sync.RWMutex
}

// NotifyOptions refines how a notification is recorded and delivered.
type NotifyOptions struct {
	// Type is stored on the record (e.g. "app", "user", "submission") and
	// may be empty.
	Type string
	// Link is the in-app path the notification points at ("/admin/apps/3").
	// Empty when there is nothing to open.
	Link string
	// ActorID is the user who performed the action. They are never a
	// recipient: an administrator does not need to be told about the app they
	// just created, and a user does not need to be told they registered.
	ActorID uint
	// Summary is the plain-text in-app content. When empty, the content
	// passed to NotifyWithOptions is used after stripEmailFraming.
	Summary string
	// SkipEmail records the notification without sending an email, for
	// callers that have already mailed the recipient through another path.
	SkipEmail bool
}

// ErrNotificationNotFound is returned when a notification does not exist
// or does not belong to the user asking for it; callers map it to 404.
var ErrNotificationNotFound = errors.New("notification not found")

// Notify creates and sends a notification using a template
// userFlags can be a specific user ID, models.NotifyAdmins, or a combination using bitwise OR (|)
func (s *NotificationService) Notify(notificationID string, title string, templatePath string, data interface{}, userFlags uint) error {
	return s.NotifyTemplate(notificationID, title, templatePath, data, userFlags, NotifyOptions{})
}

// NotifyTemplate renders an email template and delivers it. The rendered
// template is the email body; the in-app record gets opts.Summary, or the
// rendered body with its email framing stripped when no summary is given.
func (s *NotificationService) NotifyTemplate(notificationID string, title string, templatePath string, data interface{}, userFlags uint, opts NotifyOptions) error {
	// Render the template
	content, err := s.renderTemplate(templatePath, data)
	if err != nil {
		return fmt.Errorf("error rendering template: %v", err)
	}

	return s.NotifyWithOptions(notificationID, title, content, userFlags, opts)
}

// SendTemplateEmail renders a template and emails it to an address, with
// no in-app record: for recipients who may have no account yet (project
// invites by email). Nothing is sent when no mail service is configured.
func (s *NotificationService) SendTemplateEmail(to, subject, templatePath string, data interface{}) error {
	if to == "" {
		return fmt.Errorf("recipient is required")
	}
	content, err := s.renderTemplate(templatePath, data)
	if err != nil {
		return fmt.Errorf("error rendering template: %v", err)
	}
	if s.mailService == nil {
		return nil
	}
	return s.mailService.SendEmail(to, stripMarkup(subject), content)
}

// NotifyDirect creates and sends a notification with pre-rendered content
// (plain text or markdown; the email keeps it as given, the in-app record
// is reduced to plain text by stripMarkup). Use this when no email template
// applies, e.g. for notifications raised by plugins or by workflows whose
// content is composed in code.
//
// notifType is stored on the record (e.g. "submission", "plugin:asset-catalog")
// and may be empty. userFlags follows the same convention as Notify.
func (s *NotificationService) NotifyDirect(notificationID string, notifType string, title string, content string, userFlags uint) error {
	return s.NotifyWithOptions(notificationID, title, content, userFlags, NotifyOptions{Type: notifType})
}

// NotifyWithOptions is the delivery core behind Notify, NotifyTemplate and
// NotifyDirect. content is the email body; the in-app record stores
// opts.Summary when given, otherwise content with its email framing removed.
// The actor named in opts never receives a copy.
func (s *NotificationService) NotifyWithOptions(notificationID string, title string, content string, userFlags uint, opts NotifyOptions) error {
	if notificationID == "" {
		return fmt.Errorf("notification ID is required")
	}
	if title == "" {
		return fmt.Errorf("notification title is required")
	}

	inApp := opts.Summary
	if inApp == "" {
		inApp = stripEmailFraming(content)
	}
	// In-app records are plain text. Object names (apps, users, submissions)
	// are user-supplied and end up interpolated here, so any markup is
	// dropped before storage as defence in depth; the UI renders these as
	// text as well.
	inApp = stripMarkup(inApp)
	title = stripMarkup(title)

	// Handle notifications based on flags
	if userFlags&models.NotifyAdmins != 0 {
		// Send to admin users
		var adminIDs []uint
		if err := s.db.Model(&models.User{}).
			Where("is_admin = ? AND notifications_enabled = ? AND disabled = ? AND account_type <> ?", true, true, false, models.AccountTypeService).
			Pluck("id", &adminIDs).Error; err != nil {
			return fmt.Errorf("error finding admin users: %v", err)
		}

		// Send to each admin
		for _, adminID := range adminIDs {
			if adminID == opts.ActorID {
				// The admin did this themselves; there is nothing to tell them.
				continue
			}
			notification := &models.Notification{
				UserID:         adminID,
				Type:           opts.Type,
				Title:          title,
				Content:        inApp,
				Link:           opts.Link,
				NotificationID: fmt.Sprintf("%s_admin_%d", notificationID, adminID),
				SentAt:         time.Now(),
			}
			if err := s.deliver(notification, content, opts.SkipEmail); err != nil {
				// Log error but continue with other admins
				fmt.Printf("Error sending notification to admin %d: %v\n", adminID, err)
			}
		}
	}

	// Send to specific user if a user ID is provided. Disabled accounts
	// receive nothing; NotificationsEnabled is not consulted here because it
	// is the admin fan-out consent (it cannot be set on non-admins), whereas
	// this branch is feedback on the recipient's own object.
	userID := userFlags &^ models.NotifyAdmins // Clear the admin flag to get the user ID
	if userID != 0 && userID != opts.ActorID && !s.recipientDisabled(userID) {
		notification := &models.Notification{
			UserID:         userID,
			Type:           opts.Type,
			Title:          title,
			Content:        inApp,
			Link:           opts.Link,
			NotificationID: fmt.Sprintf("%s_owner", notificationID),
			SentAt:         time.Now(),
		}
		if err := s.deliver(notification, content, opts.SkipEmail); err != nil {
			return fmt.Errorf("failed to send user notification: %v", err)
		}
	}

	return nil
}

// Email framing that has no place in an in-app notification. The templates
// are written as emails ("Subject: ...", "Dear Administrator,", a sign-off);
// the bell shows the same record, where that reads as noise.
var (
	emailSubjectLine  = regexp.MustCompile(`^\s*Subject:`)
	emailGreetingLine = regexp.MustCompile(`^\s*(Dear|Hi|Hello)\b[^\n]{0,60}[,:]?\s*$`)
	emailSignOffLine  = regexp.MustCompile(`^\s*(Best regards|Kind regards|Warm regards|Regards|Sincerely|Thanks|Thank you|Cheers)\s*,?\s*$`)
	emailBoilerplate  = regexp.MustCompile(`^\s*(This is an automated (notification|message|email)|Please do not reply)`)
	blankRuns         = regexp.MustCompile(`\n{3,}`)
)

// htmlTag matches anything that looks like an HTML/XML tag, including
// unterminated ones at the end of the text.
var htmlTag = regexp.MustCompile(`<[^>]*>?`)

// Markdown emphasis and links, as composed by plugins (NotifyDirect). The
// in-app panel renders plain text, so the markers would show literally.
var (
	// One level of parentheses is allowed inside the URL ("(#alert(2))").
	mdLink      = regexp.MustCompile(`\[([^\]]*)\]\((?:[^()]|\([^()]*\))*\)`)
	mdBold      = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	mdBoldUnder = regexp.MustCompile(`__([^_]+)__`)
	mdCode      = regexp.MustCompile("`([^`]*)`")
	mdItalic    = regexp.MustCompile(`\*([^*\s](?:[^*]*[^*\s])?)\*`)
	// Underscore italics only at word boundaries, so snake_case names and
	// identifiers such as my_app_v2 keep their underscores.
	mdItalicUnder = regexp.MustCompile(`(^|[\s(])_([^_\s](?:[^_]*[^_\s])?)_([\s).,;:!?]|$)`)
)

// InAppText is text as SendOne stores it, for a caller that stores it itself.
func InAppText(text string) string { return stripMarkup(text) }

// PlainText is a name from outside for a notification's title or content that
// does not go through SendOne or NotifyWithOptions: without what stripMarkup takes
// for tags and links, but with every other character that it has.
func PlainText(name string) string {
	return stripMarkup(EscapeMarkdown(name))
}

// stripMarkup removes HTML tags and Markdown decoration from text destined
// for an in-app notification, keeping the words. It is deliberately blunt:
// notifications never carry legitimate markup, and a user-chosen object
// name has no business contributing any. Links keep their label only.
func stripMarkup(text string) string {
	if !strings.ContainsAny(text, "<*_`[\\") {
		return text
	}
	// A backslash-escaped character (EscapeMarkdown) is literal text: it is
	// set aside while the markup is stripped and put back without its
	// backslash, so the plain-text record reads as written.
	text = hideMarkdownEscapes(text)
	out := htmlTag.ReplaceAllString(text, "")
	out = mdLink.ReplaceAllString(out, "$1")
	out = mdBold.ReplaceAllString(out, "$1")
	out = mdBoldUnder.ReplaceAllString(out, "$1")
	out = mdCode.ReplaceAllString(out, "$1")
	out = mdItalic.ReplaceAllString(out, "$1")
	out = mdItalicUnder.ReplaceAllString(out, "$1$2$3")
	// The in-app record is plain text by contract: escaped link and HTML
	// syntax is stripped as well once restored (a link keeps its label, a
	// tag goes), while escaped emphasis and heading characters stay.
	out = restoreMarkdownEscapes(out)
	out = htmlTag.ReplaceAllString(out, "")
	out = mdLink.ReplaceAllString(out, "$1")
	return strings.TrimSpace(out)
}

// markdownMeta are the characters EscapeMarkdown escapes.
const markdownMeta = "\\`*_[]()<>!#"

// markdownEscapeBase is where the private-use runes standing in for
// escaped characters start while markup is stripped.
const markdownEscapeBase = 0xE000

// EscapeMarkdown backslash-escapes the markdown metacharacters of a value
// written into notification markdown (a user's justification, an app's
// name), so it reads as the text it is: no link, image, emphasis or HTML.
// The stored value is unchanged; stripMarkup removes the backslashes again
// from the in-app record.
func EscapeMarkdown(s string) string {
	if !strings.ContainsAny(s, markdownMeta) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(markdownMeta, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// hideMarkdownEscapes replaces each backslash-escaped metacharacter with a
// private-use rune, so no markup pattern matches it.
func hideMarkdownEscapes(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		// A rune already in the placeholder range (allowed in a
		// justification) must not turn into a markdown character.
		if k := int(rs[i]) - markdownEscapeBase; k >= 0 && k < len(markdownMeta) {
			b.WriteRune('?')
			continue
		}
		if rs[i] == '\\' && i+1 < len(rs) {
			if k := strings.IndexRune(markdownMeta, rs[i+1]); k >= 0 {
				b.WriteRune(rune(markdownEscapeBase + k))
				i++
				continue
			}
		}
		b.WriteRune(rs[i])
	}
	return b.String()
}

// restoreMarkdownEscapes turns the private-use runes back into the literal
// characters they stand for.
func restoreMarkdownEscapes(s string) string {
	return strings.Map(func(r rune) rune {
		if k := int(r) - markdownEscapeBase; k >= 0 && k < len(markdownMeta) {
			return rune(markdownMeta[k])
		}
		return r
	}, s)
}

// stripEmailFraming turns an email body into in-app content: the subject
// line, the greeting, the sign-off and everything after it, and "do not
// reply" boilerplate are dropped. Content that carries none of these (the
// markdown composed for NotifyDirect) passes through unchanged apart from
// trimming.
func stripEmailFraming(content string) string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	kept := make([]string, 0, len(lines))
	atTop := true
	for _, line := range lines {
		if atTop {
			if strings.TrimSpace(line) == "" || emailSubjectLine.MatchString(line) || emailGreetingLine.MatchString(line) {
				continue
			}
			atTop = false
		}
		if emailSignOffLine.MatchString(line) {
			break
		}
		if emailBoilerplate.MatchString(line) {
			continue
		}
		kept = append(kept, line)
	}
	out := strings.Join(kept, "\n")
	out = blankRuns.ReplaceAllString(out, "\n\n")
	return strings.TrimSpace(out)
}

// legacyAdminGreeting marks the one greeting the old email templates used
// on every administrator notification, wherever it sits in the body.
var legacyAdminGreeting = regexp.MustCompile(`(?m)^\s*Dear Administrator\b`)

// hasEmailFraming reports whether a stored body still carries the email
// shape that NotifyWithOptions now strips at write time: it opens with a
// "Subject:" or greeting line, or contains a "Dear Administrator" line.
func hasEmailFraming(content string) bool {
	first := ""
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			first = line
			break
		}
	}
	return emailSubjectLine.MatchString(first) || emailGreetingLine.MatchString(first) || legacyAdminGreeting.MatchString(content)
}

// BackfillLegacyBodies rewrites in-app notifications recorded before email
// framing was stripped at write time, so the bell stops showing
// "Subject: ... Dear Administrator ...". It pages through the table in id
// order and matches in Go, which works the same on SQLite and Postgres, and
// is idempotent: a rewritten body no longer matches. Returns the number of
// rows changed. Cancelling ctx stops it between queries.
func (s *NotificationService) BackfillLegacyBodies(ctx context.Context) (int64, error) {
	const pageSize = 500
	db := s.db.WithContext(ctx)
	var changed int64
	var lastID uint
	for {
		var page []models.Notification
		if err := db.Model(&models.Notification{}).Select("id", "content").
			Where("id > ?", lastID).Order("id").Limit(pageSize).Find(&page).Error; err != nil {
			return changed, fmt.Errorf("error scanning notifications: %w", err)
		}
		if len(page) == 0 {
			return changed, nil
		}
		for _, n := range page {
			lastID = n.ID
			if !hasEmailFraming(n.Content) {
				continue
			}
			clean := stripMarkup(stripEmailFraming(n.Content))
			// Never blank a row: a body that is nothing but framing is left
			// for a human rather than replaced with an empty notification.
			if clean == "" || clean == n.Content {
				continue
			}
			if err := db.Model(&models.Notification{}).Where("id = ?", n.ID).Update("content", clean).Error; err != nil {
				return changed, fmt.Errorf("error rewriting notification %d: %w", n.ID, err)
			}
			changed++
		}
	}
}

// NewNotificationService creates a new notification service
func NewNotificationService(db *gorm.DB, fromEmail, smtpHost string, smtpPort int, smtpUser, smtpPass string, mailer notifications.Mailer) *NotificationService {
	ns := &NotificationService{
		db:            db,
		fromEmail:     fromEmail,
		smtpHost:      smtpHost,
		smtpPort:      smtpPort,
		smtpUser:      smtpUser,
		smtpPass:      smtpPass,
		mailer:        mailer,
		notifications: make([]models.Notification, 0),
	}

	// Initialize mail service if mailer is provided
	if mailer != nil {
		ns.mailService = notifications.NewMailService(
			fromEmail,
			smtpHost,
			smtpPort,
			smtpUser,
			smtpPass,
			mailer,
			false,
		)
	}

	return ns
}

// GetNotifications returns all stored notifications (for testing)
func (s *NotificationService) GetNotifications() []models.Notification {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.notifications
}

// ClearNotifications clears all stored notifications (for testing)
func (s *NotificationService) ClearNotifications() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notifications = make([]models.Notification, 0)
}

// Send creates and sends a notification, preventing duplicates based on
// NotificationID. The email body is the notification content.
func (s *NotificationService) Send(notification *models.Notification) error {
	return s.deliver(notification, notification.Content, false)
}

// SendOne records n for n.UserID under exactly n.NotificationID (nothing
// happens when that ID exists, deleted records included), and emails its
// content unless skipEmail is set. Unlike NotifyWithOptions it adds no
// suffix to the ID and does not choose recipients: the caller decides who
// receives what and leaves out service accounts (spend anomaly
// notifications, cost_anomaly:<event_id>:<user_id>). It is one insert that
// skips an existing ID; created reports whether it recorded n. Markup is
// stripped from the title and content as in NotifyWithOptions.
func (s *NotificationService) SendOne(n *models.Notification, skipEmail bool) (created bool, err error) {
	n.Title = stripMarkup(n.Title)
	n.Content = stripMarkup(n.Content)
	if n.SentAt.IsZero() {
		n.SentAt = time.Now()
	}
	res := s.db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "notification_id"}}, DoNothing: true}).Create(n)
	if res.Error != nil {
		return false, fmt.Errorf("error creating notification: %v", res.Error)
	}
	if res.RowsAffected == 0 {
		return false, nil
	}
	if !skipEmail {
		return true, s.email(n, n.Content)
	}
	return true, nil
}

// deliver stores the notification and, unless skipEmail is set, emails
// emailBody to the recipient. emailBody may differ from the stored content:
// the in-app record carries a plain summary while the email keeps the full
// template. Duplicates by NotificationID are skipped.
func (s *NotificationService) deliver(notification *models.Notification, emailBody string, skipEmail bool) error {
	// No notification, bell or email, is ever addressed to a service
	// account: nobody reads it, and its address is undeliverable.
	if s.recipientIsServiceAccount(notification.UserID) {
		return nil
	}

	// For testing purposes
	s.mu.Lock()
	s.notifications = append(s.notifications, *notification)
	s.mu.Unlock()

	// Check for existing notification with same ID
	var existingNotification models.Notification
	result := s.db.Where("notification_id = ?", notification.NotificationID).First(&existingNotification)
	if result.Error == nil {
		// Notification already exists, skip
		return nil
	} else if result.Error != gorm.ErrRecordNotFound {
		// Unexpected error
		return fmt.Errorf("error checking for existing notification: %v", result.Error)
	}

	// Set sent time if not already set
	if notification.SentAt.IsZero() {
		notification.SentAt = time.Now()
	}

	// Store notification in database
	if err := s.db.Create(notification).Error; err != nil {
		return fmt.Errorf("error creating notification: %v", err)
	}

	if skipEmail {
		return nil
	}
	return s.email(notification, emailBody)
}

// EmailOne emails n, recorded earlier with SendOne and skipEmail set, to
// n.UserID unless the recipient has email delivery off or is a service
// account. Like the email of SendOne, a failed send is logged and dropped.
// It blocks for as long as the SMTP exchange takes: callers that must not
// wait run it off their path (spend anomaly notifications).
func (s *NotificationService) EmailOne(n *models.Notification) error {
	if s.recipientIsServiceAccount(n.UserID) {
		return nil
	}
	return s.email(n, n.Content)
}

// email sends emailBody to the notification's recipient when a mail
// service is configured and the recipient has not switched email delivery
// off.
func (s *NotificationService) email(notification *models.Notification, emailBody string) error {
	// Send email if mail service is configured and the recipient has not
	// switched email delivery off (the in-app record is kept either way)
	if s.mailService != nil {
		var recipient struct {
			Email                     string
			EmailNotificationsEnabled bool
		}
		if err := s.db.Model(&models.User{}).
			Select("email", "email_notifications_enabled").
			Where("id = ?", notification.UserID).
			Scan(&recipient).Error; err != nil {
			return fmt.Errorf("error finding user email: %v", err)
		}
		if !recipient.EmailNotificationsEnabled {
			return nil
		}

		if err := s.mailService.SendEmail(recipient.Email, notification.Title, emailBody); err != nil {
			// Log error but don't fail the notification creation
			fmt.Printf("Error sending email notification: %v\n", err)
		}
	}

	return nil
}

// recipientIsServiceAccount reports whether the user is a service account.
// A lookup failure counts as not: the other checks still apply.
func (s *NotificationService) recipientIsServiceAccount(userID uint) bool {
	var count int64
	if err := s.db.Model(&models.User{}).
		Where("id = ? AND account_type = ?", userID, models.AccountTypeService).
		Count(&count).Error; err != nil {
		return false
	}
	return count > 0
}

// recipientDisabled reports whether the user is switched off (or gone).
// A lookup failure counts as disabled: better to drop one notification
// than to write to a user that cannot be read.
func (s *NotificationService) recipientDisabled(userID uint) bool {
	var count int64
	if err := s.db.Model(&models.User{}).
		Where("id = ? AND disabled = ?", userID, false).
		Count(&count).Error; err != nil {
		fmt.Printf("Error checking notification recipient %d: %v\n", userID, err)
		return true
	}
	return count == 0
}

// MarkAsRead marks one of the user's notifications as read. A notification
// that does not exist or belongs to someone else yields
// ErrNotificationNotFound, so a caller cannot probe other users' ids.
func (s *NotificationService) MarkAsRead(userID uint, notificationID uint) error {
	result := s.db.Model(&models.Notification{}).
		Where("id = ? AND user_id = ?", notificationID, userID).
		Update("read", true)

	if result.Error != nil {
		return fmt.Errorf("error marking notification as read: %v", result.Error)
	}
	if result.RowsAffected == 0 {
		return ErrNotificationNotFound
	}
	return nil
}

// ListUserNotifications returns one page of the user's notifications,
// newest first, with the total for that filter. unreadOnly restricts the
// page and the total to unread ones.
// NotificationCounts is the size of a user's inbox: every notification,
// and the unread ones.
type NotificationCounts struct {
	Total  int64
	Unread int64
}

// ListUserNotifications returns one page of the user's notifications,
// newest first, plus the inbox counts. With unreadOnly the page holds only
// unread notifications and Total equals Unread. The counts come from one
// aggregate query, the page from one select.
func (s *NotificationService) ListUserNotifications(userID uint, limit, offset int, unreadOnly bool) ([]models.Notification, NotificationCounts, error) {
	var counts NotificationCounts
	err := s.db.Model(&models.Notification{}).
		Select("COUNT(*) AS total, COALESCE(SUM(CASE WHEN read = ? THEN 1 ELSE 0 END), 0) AS unread", false).
		Where("user_id = ?", userID).
		Scan(&counts).Error
	if err != nil {
		return nil, counts, fmt.Errorf("error counting notifications: %v", err)
	}

	query := s.db.Where("user_id = ?", userID)
	if unreadOnly {
		query = query.Where("read = ?", false)
		counts.Total = counts.Unread
	}

	notifications := make([]models.Notification, 0)
	if err := query.Order("sent_at DESC").Limit(limit).Offset(offset).Find(&notifications).Error; err != nil {
		return nil, counts, fmt.Errorf("error retrieving notifications: %v", err)
	}
	return notifications, counts, nil
}

// GetUserNotifications retrieves notifications for a specific user
func (s *NotificationService) GetUserNotifications(userID uint, limit, offset int) ([]models.Notification, error) {
	var notifications []models.Notification
	result := s.db.Where("user_id = ?", userID).
		Order("sent_at DESC").
		Limit(limit).
		Offset(offset).
		Find(&notifications)

	if result.Error != nil {
		return nil, fmt.Errorf("error retrieving notifications: %v", result.Error)
	}
	return notifications, nil
}

// GetUnreadCount returns the number of unread notifications for a user
func (s *NotificationService) GetUnreadCount(userID uint) (int64, error) {
	var count int64
	result := s.db.Model(&models.Notification{}).
		Where("user_id = ? AND read = ?", userID, false).
		Count(&count)

	if result.Error != nil {
		return 0, fmt.Errorf("error counting unread notifications: %v", result.Error)
	}
	return count, nil
}

// MarkAllAsRead marks all unread notifications as read for a user
func (s *NotificationService) MarkAllAsRead(userID uint) error {
	result := s.db.Model(&models.Notification{}).
		Where("user_id = ? AND read = ?", userID, false).
		Update("read", true)

	if result.Error != nil {
		return fmt.Errorf("error marking all notifications as read: %v", result.Error)
	}
	return nil
}

// GetMailer returns the mailer for testing purposes
func (s *NotificationService) GetMailer() notifications.Mailer {
	return s.mailer
}

// renderTemplate renders a template with the given data
func (s *NotificationService) renderTemplate(templateName string, data interface{}) (string, error) {
	// Define the formatDate function
	formatDate := func(t time.Time) string {
		return t.Format("January 2, 2006")
	}

	funcMap := template.FuncMap{
		"formatDate": formatDate,
	}

	// Get the base name of the template for template.New()
	baseName := filepath.Base(templateName)

	// First try the full path if provided
	// Use New().Funcs().ParseFiles() to include the custom function
	tmpl, err := template.New(baseName).Funcs(funcMap).ParseFiles(templateName)
	if err != nil {
		// If that fails, try to find the templates directory by walking up
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("error getting working directory: %v", err)
		}

		// Walk up the directory tree until we find the templates directory
		templatePath := filepath.Join("templates", templateName)
		currentDir := wd
		for {
			tryPath := filepath.Join(currentDir, templatePath)
			if _, err := os.Stat(tryPath); err == nil {
				tmpl, err = template.New(baseName).Funcs(funcMap).ParseFiles(tryPath) // Use New().Funcs() here too
				if err != nil {
					return "", fmt.Errorf("error parsing template: %v", err)
				}
				break
			}
			parent := filepath.Dir(currentDir)
			if parent == currentDir {
				// No templates directory on disk; use the embedded default.
				tmpl, err = template.New(baseName).Funcs(funcMap).ParseFS(templates.FS, baseName)
				if err != nil {
					return "", fmt.Errorf("could not find template %s: %v", templateName, err)
				}
				break
			}
			currentDir = parent
		}
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("error executing template: %v", err)
	}

	return buf.String(), nil
}
