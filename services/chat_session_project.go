package services

import (
	"context"
	"errors"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Chat sessions may name one of the user's projects to charge their chat
// spend to (DESIGN D14). Chat is not budget-checked, and no asset matching
// applies: the project only attributes the session's chat records.

// ChatSessionProjectRefusal is the refusal of charging chat to projectID for
// user, or nil: the project must be one of the user's memberships, active,
// in an active project. Community Edition refuses with the Enterprise
// refusal (402).
func (s *Service) ChatSessionProjectRefusal(ctx context.Context, user *models.User, projectID uint) error {
	if !s.ProjectsService().Enabled() {
		return projects.ErrEnterpriseFeature
	}
	return chatProjectRefusal(s.DB.WithContext(ctx), user.ID, projectID)
}

// chatProjectRefusal reads the membership and the project directly: it runs
// on every chat turn (ChatSessionProject), where the projects service's
// MyProject would also read assets and spend.
func chatProjectRefusal(db *gorm.DB, userID, projectID uint) error {
	var m models.ProjectMember
	err := db.Select("status").Where("project_id = ? AND user_id = ? AND status <> ?",
		projectID, userID, models.ProjectMemberRemoved).Take(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return projects.ErrProjectNotAllowed
	}
	if err != nil {
		return fmt.Errorf("reading the project membership: %w", err)
	}
	var p models.Project
	err = db.Select("id", "status").Take(&p, projectID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return projects.ErrProjectNotAllowed
	}
	if err != nil {
		return fmt.Errorf("reading the project: %w", err)
	}
	if p.IsArchived() {
		return projects.ErrProjectArchived
	}
	if m.Status != models.ProjectMemberActive {
		return projects.ErrMembershipSuspended
	}
	return nil
}

// SetChatSessionProject charges the session's chat to projectID (nil: no
// project) after ChatSessionProjectRefusal. The record must be the user's.
func (s *Service) SetChatSessionProject(ctx context.Context, user *models.User, record *models.ChatHistoryRecord, projectID *uint) error {
	if projectID != nil {
		if err := s.ChatSessionProjectRefusal(ctx, user, *projectID); err != nil {
			return err
		}
	}
	if err := s.DB.WithContext(ctx).Model(&models.ChatHistoryRecord{}).Where("id = ?", record.ID).
		Update("project_id", projectID).Error; err != nil {
		return fmt.Errorf("setting the chat session's project: %w", err)
	}
	record.ProjectID = projectID
	return nil
}

// ChatSessionProject is the project a chat turn of the session is charged
// to, or nil. The session's project is re-checked on every turn: a user who
// left, was suspended or whose project was archived since the selection is
// charged to no project (the selection stays, so a rejoin resumes it).
func (s *Service) ChatSessionProject(ctx context.Context, userID uint, sessionID string) *uint {
	if !s.ProjectsService().Enabled() {
		return nil // Community Edition: no query per turn
	}
	var record models.ChatHistoryRecord
	if err := s.DB.WithContext(ctx).Select("project_id").Where("session_id = ?", sessionID).
		Take(&record).Error; err != nil || record.ProjectID == nil {
		return nil
	}
	if chatProjectRefusal(s.DB.WithContext(ctx), userID, *record.ProjectID) != nil {
		return nil
	}
	return record.ProjectID
}
