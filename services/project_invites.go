package services

import (
	"context"
	"log/slog"

	"github.com/TykTechnologies/midsommar/v2/models"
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
