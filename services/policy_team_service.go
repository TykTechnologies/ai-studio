package services

import (
	"errors"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The assignments of policy packs to teams (Enterprise, TAS-110). They are in
// a table of their own, with ids of their own.

// maxTeamPolicyPriority is the highest priority an admin can give. A team that
// is added at the end may go beyond it.
const maxTeamPolicyPriority = 10000

// TeamPolicyInput assigns a pack to an agent type for the members of a team.
type TeamPolicyInput struct {
	AgentType string
	GroupID   uint
	PackID    string
	// Priority decides for someone in several teams: the lowest wins. One that
	// another team has is refused. Without one the team keeps its priority, and
	// a new one comes last.
	Priority *int
	// Confirmed is as for PolicyPackService.Publish.
	Confirmed []string
}

// TeamAssignments lists the teams' assignments of packID (every pack when
// empty), by agent type and priority.
func (s *PolicyPackService) TeamAssignments(packID string) ([]models.AgentPolicyAssignment, error) {
	q := s.db
	if packID != "" {
		q = q.Where("pack_id = ?", packID)
	}
	out, err := models.TeamPolicyAssignments(q)
	if err != nil {
		return nil, err
	}
	return out, models.SetCurrentPolicyVersions(s.db, out)
}

// AssignTeam makes a pack the policy of an agent type for a team, replacing
// the pack assigned there.
func (s *PolicyPackService) AssignTeam(in TeamPolicyInput) (PolicyAssignmentChange, error) {
	var none, out PolicyAssignmentChange
	if in.AgentType == "" {
		return none, policyPackInvalid("a team's policy pack is assigned per agent type")
	}
	if in.Priority != nil && (*in.Priority < 1 || *in.Priority > maxTeamPolicyPriority) {
		return none, policyPackInvalid("priority must be 1 to %d", maxTeamPolicyPriority)
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		// This lock also lets one admin at a time add to an agent type's teams.
		if err := requireRow(lockRows(tx), &models.CatalogAgentType{}, in.AgentType, "agent type %q does not exist"); err != nil {
			return err
		}
		// A delete of the team at the same time waits, and is then refused.
		if err := requireRow(lockRowsFor(tx, "SHARE"), &models.Group{}, in.GroupID, "team %d does not exist"); err != nil {
			return err
		}
		v, err := assignableVersion(tx, in.PackID, nil, models.AgentPolicyAssignment{AgentType: in.AgentType, GroupID: &in.GroupID}, in.Confirmed)
		if err != nil {
			return err
		}
		var rows []models.AgentPolicyGroupAssignment
		if err := lockRows(tx).Where("agent_type = ?", in.AgentType).Order("priority").Find(&rows).Error; err != nil {
			return err
		}
		own := models.AgentPolicyGroupAssignment{AgentType: in.AgentType, GroupID: in.GroupID}
		if i := slices.IndexFunc(rows, func(r models.AgentPolicyGroupAssignment) bool { return r.GroupID == in.GroupID }); i >= 0 {
			own = rows[i]
			old := own.Assignment()
			before := []models.AgentPolicyAssignment{old}
			if err := models.SetCurrentPolicyVersions(tx, before); err != nil {
				return err
			}
			out.Old = &before[0]
			rows = slices.Delete(rows, i, i+1)
		}
		if own.PackID != in.PackID && !policyOffered(in.AgentType) {
			return policyNotOffered(in.AgentType)
		}
		own.PackID = in.PackID
		switch {
		case in.Priority != nil:
			own.Priority = *in.Priority
		case own.ID == 0 && len(rows) > 0:
			own.Priority = rows[len(rows)-1].Priority + 1
		case own.ID == 0:
			own.Priority = 1
		}
		for _, r := range rows {
			if r.Priority == own.Priority {
				return policyPackInvalid("team %d has priority %d for agent type %q already; use another one", r.GroupID, r.Priority, in.AgentType)
			}
		}
		if err := tx.Save(&own).Error; err != nil {
			if models.IsUniqueViolation(err) {
				return ErrPolicyAssignmentConflict
			}
			return err
		}
		a := own.Assignment()
		a.PackVersion, a.Checksum = v.Version, v.Checksum
		out.New = &a
		return nil
	})
	if err != nil {
		return none, err
	}
	return out, nil
}

// UnassignTeam removes a team's assignment and returns it as it was then. The
// next one in ResolveAgentPolicy's order, if any, then applies to its members.
func (s *PolicyPackService) UnassignTeam(id uint) (*models.AgentPolicyAssignment, error) {
	var removed []models.AgentPolicyAssignment
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var row models.AgentPolicyGroupAssignment
		err := lockRows(tx).Take(&row, id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrPolicyAssignmentNotFound
		}
		if err != nil {
			return err
		}
		removed = []models.AgentPolicyAssignment{row.Assignment()}
		if err := models.SetCurrentPolicyVersions(tx, removed); err != nil {
			return err
		}
		return tx.Delete(&row).Error
	})
	if err != nil {
		return nil, err
	}
	return &removed[0], nil
}
