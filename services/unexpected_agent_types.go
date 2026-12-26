package services

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

const (
	unexpectedAgentTypesDelay = time.Minute
	unexpectedAgentTypesEvery = 10 * time.Minute
	// unexpectedAgentTypesWindow is how far back calls are looked at; an edge
	// can send its records late.
	unexpectedAgentTypesWindow = 24 * time.Hour
)

// RunUnexpectedAgentTypeAlerts reports unexpected agent types until ctx ends,
// on the leader replica only (replicas.IsLeader; a notification's id is unique,
// so a change of leader repeats nothing). It reads the records instead of
// watching the calls: a headless control plane stores its edges' calls too, but
// has no notifications. notifier is the one with the mail server: the service's
// own NotificationService sends no email.
func (s *Service) RunUnexpectedAgentTypeAlerts(ctx context.Context, notifier *NotificationService) {
	timer := time.NewTimer(unexpectedAgentTypesDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if replicas.IsLeader() {
			if err := s.NotifyUnexpectedAgentTypes(ctx, notifier, time.Now()); err != nil && ctx.Err() == nil {
				slog.Warn("unexpected agent types could not be reported", "error", err)
			}
		}
		timer.Reset(unexpectedAgentTypesEvery)
	}
}

// NotifyUnexpectedAgentTypes tells the administrators and a project's Leads
// about each agent type that called the project's LLMs although the project
// does not expect it (projects.UnexpectedAgentTypes): once per project, agent
// type and UTC day of its latest call.
func (s *Service) NotifyUnexpectedAgentTypes(ctx context.Context, notifier *NotificationService, now time.Time) error {
	db := s.DB.WithContext(ctx)
	found, err := projects.UnexpectedAgentTypes(db, projects.Range{Start: now.Add(-unexpectedAgentTypesWindow).UTC(), End: now.UTC()})
	if err != nil {
		return err
	}
	for _, u := range found {
		leads, err := models.ProjectRoleUserIDs(db, u.ProjectID, models.ProjectRoleLead)
		if err != nil {
			return err
		}
		var users []models.User
		if err := db.Select("id", "is_admin").
			Where("disabled = ? AND account_type <> ?", false, models.AccountTypeService).
			Where("(is_admin = ? AND notifications_enabled = ?) OR (is_admin = ? AND id IN ?)", true, true, false, leads).
			Order("id").Find(&users).Error; err != nil {
			return err
		}
		title, content, err := s.unexpectedAgentTypeText(ctx, u)
		if err != nil {
			return err
		}
		for _, user := range users {
			link := fmt.Sprintf("/portal/projects/%d", u.ProjectID)
			if user.IsAdmin {
				link = fmt.Sprintf("/admin/projects/%d", u.ProjectID)
			}
			if _, err := notifier.SendOne(&models.Notification{
				NotificationID: fmt.Sprintf("agent_type_unexpected:%d:%s:%s:%d", u.ProjectID, u.LastCall.Format(time.DateOnly), u.AgentType, user.ID),
				Type:           "project", Title: title, Content: content, Link: link, UserID: user.ID,
			}, false); err != nil {
				slog.Warn("unexpected agent type notification not sent", "project_id", u.ProjectID, "user_id", user.ID, "error", err)
			}
		}
	}
	return nil
}

func (s *Service) unexpectedAgentTypeText(ctx context.Context, u projects.UnexpectedAgentType) (title, content string, err error) {
	var app models.App
	if err := s.DB.WithContext(ctx).Unscoped().Select("id", "name").Where("id = ?", u.AppID).Limit(1).Find(&app).Error; err != nil {
		return "", "", err
	}
	trust := "The client named this agent type itself; it is not verified."
	switch {
	case u.Verified():
		trust = "The agent type is verified."
	case u.Source == authidentity.AgentTypeDetected:
		trust = "The agent type was detected from the request; it is not verified."
	}
	name, agentType := EscapeMarkdown(u.ProjectName), EscapeMarkdown(u.AgentType)
	content = fmt.Sprintf("Project %s received LLM calls from the agent type %s, which is not one of its expected agent types (%s). %s\n\nLatest call: %s UTC, App %s.\n\nIf this agent type may be used, add it to the project's expected agent types.",
		name, agentType, EscapeMarkdown(strings.Join(u.Expected, ", ")), trust, u.LastCall.Format("2006-01-02 15:04"), EscapeMarkdown(app.Name))
	return fmt.Sprintf("Unexpected agent type in project %s: %s", name, agentType), content, nil
}
