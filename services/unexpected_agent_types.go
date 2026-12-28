package services

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/notifications"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Variable for tests.
var (
	unexpectedAgentTypesDelay = time.Minute
	unexpectedAgentTypesEvery = 10 * time.Minute
)

const (
	// unexpectedAgentTypesWindow is how far back calls are looked at; an edge
	// can send its records late.
	unexpectedAgentTypesWindow = 24 * time.Hour
	// unexpectedAgentTypeEmails bounds the emails waiting to be sent: a run
	// can report many projects at once.
	unexpectedAgentTypeEmails = 4096
)

// RunUnexpectedAgentTypeAlerts reports unexpected agent types until ctx ends,
// on the leader replica only (a notification's id is unique, so a change of
// leader repeats nothing). isLeader asks this Studio's own lease: pkg/replicas
// answers true once Stop has disconnected the cluster. It reads the records instead of
// watching the calls: a headless control plane stores its edges' calls too, but
// has no notifications. notifier is the one with the mail server: the service's
// own NotificationService sends no email.
func (s *Service) RunUnexpectedAgentTypeAlerts(ctx context.Context, isLeader func() bool, notifier *NotificationService) {
	emails := notifications.NewEmailQueue(unexpectedAgentTypeEmails, notifications.EmailSendTimeout)
	defer emails.Stop()
	timer := time.NewTimer(unexpectedAgentTypesDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if isLeader() {
			if err := s.NotifyUnexpectedAgentTypes(ctx, notifier, emails, time.Now()); err != nil && ctx.Err() == nil {
				slog.Warn("unexpected agent types could not be reported", "error", err)
			}
		}
		timer.Reset(unexpectedAgentTypesEvery)
	}
}

// NotifyUnexpectedAgentTypes tells the administrators and a project's Leads
// about each agent type that called the project's LLMs although the project
// does not expect it (projects.UnexpectedAgentTypes): once per project, agent
// type and UTC day of its latest call. The emails go through the queue, so a
// mail server that doesn't answer holds up nothing here.
func (s *Service) NotifyUnexpectedAgentTypes(ctx context.Context, notifier *NotificationService, emails *notifications.EmailQueue, now time.Time) error {
	db := s.DB.WithContext(ctx)
	found, err := projects.UnexpectedAgentTypes(db, now.Add(-unexpectedAgentTypesWindow).UTC(), now.UTC())
	if err != nil {
		return err
	}
	recipients := map[uint][]models.User{} // by project
	var ids []string
	for _, u := range found {
		if _, ok := recipients[u.ProjectID]; !ok {
			if recipients[u.ProjectID], err = unexpectedAgentTypeRecipients(db, u.ProjectID); err != nil {
				return err
			}
		}
		for _, user := range recipients[u.ProjectID] {
			ids = append(ids, unexpectedAgentTypeNotificationID(u, user))
		}
	}
	sent := map[string]bool{}
	for some := range slices.Chunk(ids, 1000) {
		var known []string
		if err := db.Unscoped().Model(&models.Notification{}).Where("notification_id IN ?", some).Pluck("notification_id", &known).Error; err != nil {
			return err
		}
		for _, id := range known {
			sent[id] = true
		}
	}
	for _, u := range found {
		users := slices.DeleteFunc(slices.Clone(recipients[u.ProjectID]), func(user models.User) bool {
			return sent[unexpectedAgentTypeNotificationID(u, user)]
		})
		if len(users) == 0 {
			continue
		}
		title, content, err := s.unexpectedAgentTypeText(ctx, u)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slog.Warn("unexpected agent type not reported", "project_id", u.ProjectID, "error", err)
			continue
		}
		for _, user := range users {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			link := fmt.Sprintf("/portal/projects/%d", u.ProjectID)
			if user.IsAdmin {
				link = fmt.Sprintf("/admin/projects/%d", u.ProjectID)
			}
			n := &models.Notification{
				NotificationID: unexpectedAgentTypeNotificationID(u, user),
				Type:           "project", Title: title, Content: content, Link: link, UserID: user.ID,
			}
			created, err := notifier.SendOne(n, true)
			if err != nil {
				slog.Warn("unexpected agent type notification not sent", "project_id", u.ProjectID, "user_id", user.ID, "error", err)
			}
			if created {
				emails.Add(n.NotificationID, n.UserID, func() error { return notifier.EmailOne(n) })
			}
		}
	}
	return nil
}

func unexpectedAgentTypeNotificationID(u projects.UnexpectedAgentType, user models.User) string {
	return fmt.Sprintf("agent_type_unexpected:%d:%s:%s:%d", u.ProjectID, u.LastCall.Format(time.DateOnly), u.AgentType, user.ID)
}

// unexpectedAgentTypeRecipients are the administrators with notifications on,
// and the project's Leads.
func unexpectedAgentTypeRecipients(db *gorm.DB, projectID uint) ([]models.User, error) {
	leads, err := models.ProjectRoleUserIDs(db, projectID, models.ProjectRoleLead)
	if err != nil {
		return nil, err
	}
	var users []models.User
	err = db.Select("id", "is_admin").
		Where("disabled = ? AND account_type <> ?", false, models.AccountTypeService).
		Where("(is_admin = ? AND notifications_enabled = ?) OR id IN ?", true, true, leads).
		Order("id").Find(&users).Error
	return users, err
}

func (s *Service) unexpectedAgentTypeText(ctx context.Context, u projects.UnexpectedAgentType) (title, content string, err error) {
	db := s.DB.WithContext(ctx)
	appID, err := u.SourceApp(db)
	if err != nil {
		return "", "", err
	}
	var app models.App
	if err := db.Unscoped().Select("id", "name").Where("id = ?", appID).Limit(1).Find(&app).Error; err != nil {
		return "", "", err
	}
	trust := "The client named this agent type itself; it is not verified."
	switch {
	case u.Verified():
		trust = "The agent type is verified."
	case u.Source == authidentity.AgentTypeDetected:
		trust = "The agent type was detected from the request; it is not verified."
	}
	// An agent type can hold anything an edge or a client sent, and the title
	// is an email's subject.
	name, agentType := EscapeMarkdown(u.ProjectName), EscapeMarkdown(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, u.AgentType))
	from := ""
	if app.Name != "" {
		from = ", App " + EscapeMarkdown(app.Name)
	}
	content = fmt.Sprintf("Project %s received LLM calls from the agent type %s, which is not one of its expected agent types (%s). %s\n\nLatest such call: %s UTC%s.\n\nIf this agent type may be used, add it to the project's expected agent types.",
		name, agentType, EscapeMarkdown(strings.Join(u.Expected, ", ")), trust, u.SourceCall.Format("2006-01-02 15:04"), from)
	return fmt.Sprintf("Unexpected agent type in project %s: %s", name, agentType), content, nil
}
