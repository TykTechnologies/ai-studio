package services

import (
	"context"
	"log/slog"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// MatchProjectInvites attaches the pending project invites sent to the
// user's email address before they had an account, when Studio trusts that
// address (see projects.Service.MatchEmailInvites). It runs at sign-in and
// when an account is created; a failure is logged and never fails either.
func (s *Service) MatchProjectInvites(user *models.User) {
	if user == nil || user.ID == 0 || s.DB == nil {
		return
	}
	if err := s.ProjectsService().MatchEmailInvites(context.Background(), user); err != nil {
		slog.Warn("matching project invites", "user_id", user.ID, "error", err)
	}
}

// The projects service sends email invites through the Notifier it is
// given when that Notifier is also an EmailSender (Deps.Notifier).
var (
	_ projects.Notifier    = (*NotificationService)(nil)
	_ projects.EmailSender = (*NotificationService)(nil)
)
