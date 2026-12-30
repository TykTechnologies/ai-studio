package services

import (
	"errors"
	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func (s *Service) validateGroupName(name string, groupID uint) error {
	if name == "" {
		return helpers.NewBadRequestError("group name is required")
	}

	isUnique, err := models.IsGroupNameUnique(s.DB, name, groupID)
	if err != nil {
		return helpers.NewInternalServerError("error checking group name uniqueness: " + err.Error())
	}

	if !isUnique {
		return helpers.NewBadRequestError("group name already exists")
	}

	return nil
}

// refuseServiceAccountMembers answers 422 when the member list names a
// service account: they belong to no team (decision D9).
func (s *Service) refuseServiceAccountMembers(userIDs []uint) error {
	if err := models.RefuseServiceAccountMembers(s.DB, userIDs); err != nil {
		if errors.Is(err, models.ErrServiceAccountTeams) {
			return serviceAccountTeamsRefusal()
		}
		return err
	}
	return nil
}

func (s *Service) CreateGroup(name string, userIDs, catalogueIDs, dataCatalogueIDs, toolCatalogueIDs []uint) (*models.Group, error) {
	return s.CreateGroupWithRef(models.ExternalRef{}, name, userIDs, catalogueIDs, dataCatalogueIDs, toolCatalogueIDs)
}

// CreateGroupWithRef is CreateGroup with the group's external_id and
// managed_by (POST and PUT by external_id).
func (s *Service) CreateGroupWithRef(ref models.ExternalRef, name string, userIDs, catalogueIDs, dataCatalogueIDs, toolCatalogueIDs []uint) (*models.Group, error) {
	if err := s.validateGroupName(name, 0); err != nil {
		return nil, err
	}
	if err := s.refuseServiceAccountMembers(userIDs); err != nil {
		return nil, err
	}

	group := &models.Group{
		Name:        name,
		ExternalRef: ref,
	}

	group.ParseAssociations(userIDs, catalogueIDs, dataCatalogueIDs, toolCatalogueIDs)

	if err := group.Create(s.DB); err != nil {
		return nil, err
	}

	// Emit system event
	if s.SystemEvents != nil {
		s.SystemEvents.EmitGroupCreated(group, group.ID, 0)
	}

	return group, nil
}

func (s *Service) GetGroupByID(id uint, preloads ...string) (*models.Group, error) {
	group := models.NewGroup()
	if err := group.Get(s.DB, id, preloads...); err != nil {
		return nil, err
	}
	return group, nil
}

func (s *Service) UpdateGroup(id uint, name string, userIDs, catalogueIDs, dataCatalogueIDs, toolCatalogueIDs []uint) (*models.Group, error) {
	return s.UpdateGroupWithRef(id, models.ExternalRef{}, name, userIDs, catalogueIDs, dataCatalogueIDs, toolCatalogueIDs)
}

// UpdateGroupWithRef is UpdateGroup that also sets the external_id (once,
// while the group has none) and managed_by; empty ref fields keep the
// stored ones.
func (s *Service) UpdateGroupWithRef(id uint, ref models.ExternalRef, name string, userIDs, catalogueIDs, dataCatalogueIDs, toolCatalogueIDs []uint) (*models.Group, error) {
	if err := s.validateGroupName(name, id); err != nil {
		return nil, err
	}
	if err := s.refuseServiceAccountMembers(userIDs); err != nil {
		return nil, err
	}

	group, err := s.GetGroupByID(id, "Users", "Catalogues", "DataCatalogues", "ToolCatalogues")
	if err != nil {
		return nil, err
	}

	// Everyone leaving or joining may gain or lose team-derived roles.
	var affected []uint
	if current, _, _, _ := group.ExtractAssociationsIDs(); !models.SameIDs(current, userIDs) {
		affected = append(current, userIDs...)
	}

	// New members of a team with roles bound to it take admin seats.
	err = s.inUserChange(func(tx *gorm.DB) error {
		refChanged := ref.ExternalID != "" && ref.ExternalID != group.ExternalID ||
			ref.ManagedBy != "" && ref.ManagedBy != group.ManagedBy
		if name != "" && name != group.Name || refChanged {
			if name != "" {
				group.Name = name
			}
			setRef(&group.ExternalRef, ref)
			if err := group.Update(tx); err != nil {
				return err
			}
		}

		associations := group.GetAssociationsToUpdate(userIDs, catalogueIDs, dataCatalogueIDs, toolCatalogueIDs)

		for _, assoc := range associations {
			if assoc.NeedsUpdate {
				if err := group.ReplaceAssociation(tx, assoc.Name, assoc.GetValue()); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := s.syncAdminFlags(affected...); err != nil {
		return nil, err
	}

	// Emit system event
	if s.SystemEvents != nil {
		s.SystemEvents.EmitGroupUpdated(group, group.ID, 0)
	}

	return group, nil
}

func (s *Service) DeleteGroup(id uint) error {
	if err := s.DeleteGroupNoEvent(id); err != nil {
		return err
	}
	// Emit system event
	if s.SystemEvents != nil {
		s.SystemEvents.EmitGroupDeleted(id, 0)
	}
	return nil
}

// ErrGroupHasPolicy refuses to delete a team that a policy pack is assigned to.
var ErrGroupHasPolicy = errors.New("a policy pack is assigned to the team; remove the assignment first")

// DeleteGroupNoEvent is DeleteGroup without the deleted event: DELETE by
// external_id emits it, with the external_id.
func (s *Service) DeleteGroupNoEvent(id uint) error {
	group, err := s.GetGroupByID(id)
	if err != nil {
		return err
	}

	tx := s.DB.Begin()
	if tx.Error != nil {
		return tx.Error
	}

	// Without its policy the members would get a looser one, or none, so an
	// admin removes that first. The lock is for an assignment at the same time
	// (AssignTeam, StartRollout); it lets members be added, which refers to the row too.
	// Another delete that was first leaves nothing to do, which is no error.
	if err := lockRowsFor(tx, "NO KEY UPDATE").Select("id").Limit(1).Find(&models.Group{}, group.ID).Error; err != nil {
		tx.Rollback()
		return err
	}
	var policies int64
	if err := tx.Model(&models.AgentPolicyGroupAssignment{}).Where("group_id = ?", group.ID).Count(&policies).Error; err != nil {
		tx.Rollback()
		return err
	}
	if policies > 0 {
		tx.Rollback()
		return ErrGroupHasPolicy
	}
	// The same goes for a version that the team gets before others.
	staged, err := groupInRollout(tx, group.ID)
	if err != nil {
		tx.Rollback()
		return err
	}
	if staged {
		tx.Rollback()
		return ErrGroupInRollout
	}

	// Members lose any roles the team carried; capture them before the
	// membership rows disappear so their admin flag can be recomputed.
	var members []uint
	if err := tx.Table("user_groups").Where("group_id = ?", group.ID).Pluck("user_id", &members).Error; err != nil {
		tx.Rollback()
		return err
	}

	if err := group.ClearAssociations(tx); err != nil {
		tx.Rollback()
		return err
	}

	// Role bindings go with the team (table exists in both editions).
	if err := tx.Where("subject_type = ? AND subject_id = ?", models.RoleBindingSubjectGroup, group.ID).
		Delete(&models.RoleBinding{}).Error; err != nil {
		tx.Rollback()
		return err
	}

	// The team's budget goes with it, and nobody keeps it as budget team.
	// Its Apps and past spend keep their team attribution for reporting.
	if err := tx.Where("group_id = ?", group.ID).Delete(&models.TeamBudget{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Model(&models.User{}).Where("budget_team_id = ?", group.ID).
		Update("budget_team_id", nil).Error; err != nil {
		tx.Rollback()
		return err
	}

	if err := group.Delete(tx); err != nil {
		tx.Rollback()
		return err
	}

	if err := tx.Commit().Error; err != nil {
		return err
	}

	return s.syncAdminFlags(members...)
}

func (s *Service) AddUserToGroup(userID, groupID uint) error {
	user, err := s.GetUserByID(userID)
	if err != nil {
		return err
	}
	if user.IsServiceAccount() {
		return serviceAccountTeamsRefusal()
	}

	group, err := s.GetGroupByID(groupID)
	if err != nil {
		return err
	}

	// Joining a team with roles bound to it is an admin seat.
	if err := s.EntitlementsService().GuardUserChange(s.DB, func(tx *gorm.DB) error { return group.AddUser(tx, user) }); err != nil {
		return err
	}
	return s.syncAdminFlags(userID)
}

func (s *Service) RemoveUserFromGroup(userID, groupID uint) error {
	user, err := s.GetUserByID(userID)
	if err != nil {
		return err
	}

	group, err := s.GetGroupByID(groupID)
	if err != nil {
		return err
	}

	if err := group.RemoveUser(s.DB, user); err != nil {
		return err
	}
	return s.syncAdminFlags(userID)
}

func (s *Service) GetGroupUsers(groupID uint, pageSize int, pageNumber int, all bool) (models.Users, int64, int, error) {
	var users models.Users
	totalCount, totalPages, err := users.GetGroupUsersPaginated(s.DB, groupID, pageSize, pageNumber, all)
	if err != nil {
		return nil, 0, 0, err
	}
	return users, totalCount, totalPages, nil
}

func (s *Service) GetAllGroups(pageSize int, pageNumber int, all bool, sort string, scopes ...func(*gorm.DB) *gorm.DB) (models.Groups, int64, int, error) {
	var groups models.Groups
	totalCount, totalPages, err := groups.GetAll(s.DB.Scopes(scopes...), pageSize, pageNumber, all, sort, "Catalogues", "DataCatalogues", "ToolCatalogues")
	if err != nil {
		return nil, 0, 0, err
	}
	return groups, totalCount, totalPages, nil
}

func (s *Service) SearchGroups(term string, pageSize int, pageNumber int, all bool, sort string, scopes ...func(*gorm.DB) *gorm.DB) (models.Groups, int64, int, error) {
	var groups models.Groups
	totalCount, totalPages, err := groups.SearchByTerm(s.DB.Scopes(scopes...), term, pageSize, pageNumber, all, sort, "Catalogues", "DataCatalogues", "ToolCatalogues")
	if err != nil {
		return nil, 0, 0, err
	}
	return groups, totalCount, totalPages, nil
}

// GetGroupsWithMemberCounts lists the groups (scopes filter them, e.g. by
// external_id) with their member counts.
func (s *Service) GetGroupsWithMemberCounts(term string, pageSize int, pageNumber int, all bool, sort string, scopes ...func(*gorm.DB) *gorm.DB) (models.Groups, []models.GroupMemberCount, int64, int, error) {
	var groups models.Groups
	var totalCount int64
	var totalPages int
	var err error

	if term != "" {
		groups, totalCount, totalPages, err = s.SearchGroups(term, pageSize, pageNumber, all, sort, scopes...)
	} else {
		groups, totalCount, totalPages, err = s.GetAllGroups(pageSize, pageNumber, all, sort, scopes...)
	}

	if err != nil {
		return nil, nil, 0, 0, err
	}

	memberCounts, err := groups.GetGroupsMemberCounts(s.DB)
	if err != nil {
		return nil, nil, 0, 0, err
	}

	return groups, memberCounts, totalCount, totalPages, nil
}

func (s *Service) SearchGroupsByNameStub(stub string) (models.Groups, error) {
	var groups models.Groups
	if err := groups.GetByNameStub(s.DB, stub); err != nil {
		return nil, err
	}
	return groups, nil
}

func (s *Service) AddCatalogueToGroup(catalogueID, groupID uint) error {
	catalogue, err := s.GetCatalogueByID(catalogueID)
	if err != nil {
		return err
	}

	group, err := s.GetGroupByID(groupID)
	if err != nil {
		return err
	}

	return group.AddCatalogue(s.DB, catalogue)
}

func (s *Service) RemoveCatalogueFromGroup(catalogueID, groupID uint) error {
	catalogue, err := s.GetCatalogueByID(catalogueID)
	if err != nil {
		return err
	}

	group, err := s.GetGroupByID(groupID)
	if err != nil {
		return err
	}

	return group.RemoveCatalogue(s.DB, catalogue)
}

func (s *Service) GetGroupCatalogues(groupID uint, scopes ...func(*gorm.DB) *gorm.DB) (models.Catalogues, error) {
	group, err := s.GetGroupByID(groupID)
	if err != nil {
		return nil, err
	}

	if err := group.GetCatalogues(s.DB.Scopes(scopes...).Session(&gorm.Session{})); err != nil {
		return nil, err
	}

	return group.Catalogues, nil
}

func (s *Service) GetGroupsByUserID(userID uint) (models.Groups, error) {
	var groups models.Groups
	err := groups.GetGroupsByUserID(s.DB, userID)
	if err != nil {
		return nil, err
	}
	return groups, nil
}

func (s *Service) AddDataCatalogueToGroup(dataCatalogueID, groupID uint) error {
	dataCatalogue, err := s.GetDataCatalogueByID(dataCatalogueID)
	if err != nil {
		return err
	}

	group, err := s.GetGroupByID(groupID)
	if err != nil {
		return err
	}

	return group.AddDataCatalogue(s.DB, dataCatalogue)
}

func (s *Service) RemoveDataCatalogueFromGroup(dataCatalogueID, groupID uint) error {
	dataCatalogue, err := s.GetDataCatalogueByID(dataCatalogueID)
	if err != nil {
		return err
	}

	group, err := s.GetGroupByID(groupID)
	if err != nil {
		return err
	}

	return group.RemoveDataCatalogue(s.DB, dataCatalogue)
}

func (s *Service) GetGroupDataCatalogues(groupID uint, scopes ...func(*gorm.DB) *gorm.DB) (models.DataCatalogues, error) {
	group, err := s.GetGroupByID(groupID)
	if err != nil {
		return nil, err
	}

	if err := group.GetDataCatalogues(s.DB.Scopes(scopes...).Session(&gorm.Session{})); err != nil {
		return nil, err
	}

	return group.DataCatalogues, nil
}

func (s *Service) AddToolCatalogueToGroup(toolCatalogueID, groupID uint) error {
	toolCatalogue, err := s.GetToolCatalogueByID(toolCatalogueID)
	if err != nil {
		return err
	}

	group, err := s.GetGroupByID(groupID)
	if err != nil {
		return err
	}

	return group.AddToolCatalogue(s.DB, toolCatalogue)
}

func (s *Service) RemoveToolCatalogueFromGroup(toolCatalogueID, groupID uint) error {
	toolCatalogue, err := s.GetToolCatalogueByID(toolCatalogueID)
	if err != nil {
		return err
	}

	group, err := s.GetGroupByID(groupID)
	if err != nil {
		return err
	}

	return group.RemoveToolCatalogue(s.DB, toolCatalogue)
}

// GetGroupToolCatalogues pages a team's tool catalogues; scopes narrow them
// before the count (e.g. the caller's Workspaces).
func (s *Service) GetGroupToolCatalogues(groupID uint, pageSize int, pageNumber int, all bool, scopes ...func(*gorm.DB) *gorm.DB) (models.ToolCatalogues, int64, int, error) {
	group, err := s.GetGroupByID(groupID)
	if err != nil {
		return nil, 0, 0, err
	}

	totalCount, totalPages, err := group.GetToolCatalogues(s.DB.Scopes(scopes...).Session(&gorm.Session{}), pageSize, pageNumber, all)
	if err != nil {
		return nil, 0, 0, err
	}

	return group.ToolCatalogues, totalCount, totalPages, nil
}

func (s *Service) UpdateGroupCatalogues(id uint, catalogueIDs, dataCatalogueIDs, toolCatalogueIDs []uint) error {
	group, err := s.GetGroupByID(id, "Catalogues", "DataCatalogues", "ToolCatalogues")
	if err != nil {
		return err
	}

	associations := group.GetAssociationsToUpdate([]uint{}, catalogueIDs, dataCatalogueIDs, toolCatalogueIDs)

	tx := s.DB.Begin()

	for _, assoc := range associations {
		if assoc.Name != "Users" && assoc.NeedsUpdate {
			if err := group.ReplaceAssociation(tx, assoc.Name, assoc.GetValue()); err != nil {
				tx.Rollback()
				return err
			}
		}
	}

	return tx.Commit().Error
}

// GroupOwnerIDs returns the team's owners (models.GroupOwnerIDs).
func (s *Service) GroupOwnerIDs(groupID uint) ([]uint, error) {
	return models.GroupOwnerIDs(s.DB, groupID)
}

// SetGroupOwners replaces the team's owners, who receive its spend anomaly
// notifications and see its anomalies. Each must be a member
// (models.ErrGroupOwnerNotMember); removing a member later removes their
// ownership.
func (s *Service) SetGroupOwners(groupID uint, ownerIDs []uint) error {
	return s.DB.Transaction(func(tx *gorm.DB) error {
		return models.SetGroupOwners(tx, groupID, ownerIDs)
	})
}
