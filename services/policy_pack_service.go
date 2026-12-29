package services

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/cluster"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// PolicyPackService manages the policy packs of coding agents: their
// immutable versions, which one is current, and what they are assigned to.
//
// An assignment always follows the pack's current version, so a publish or
// a rollback is what changes the policy of everyone it is assigned to.
// Assign, Publish, Rollback and Delete lock the pack's row first; that keeps
// the assignments, the current version and a delete consistent.
type PolicyPackService struct {
	db *gorm.DB
}

// NewPolicyPackService creates a PolicyPackService.
func NewPolicyPackService(db *gorm.DB) *PolicyPackService {
	return &PolicyPackService{db: db}
}

var (
	ErrPolicyPackNotFound        = errors.New("policy pack not found")
	ErrPolicyPackVersionNotFound = errors.New("policy pack version not found")
	ErrPolicyPackExists          = errors.New("a policy pack with this id already exists")
	ErrPolicyPackIDUsed          = errors.New("a deleted policy pack had this id, and records may still name it; use another id")
	ErrPolicyPackAssigned        = errors.New("the policy pack is still assigned; remove its assignments first")
	ErrPolicyAssignmentConflict  = errors.New("someone else assigned a policy pack there at the same time; try again")
	ErrPolicyAssignmentNotFound  = errors.New("policy pack assignment not found")
)

// PolicyPackInputError is a refused field.
type PolicyPackInputError struct{ Msg string }

func (e *PolicyPackInputError) Error() string { return e.Msg }

func policyPackInvalid(format string, args ...any) error {
	return &PolicyPackInputError{Msg: fmt.Sprintf(format, args...)}
}

// PolicyLockError refuses a policy with locked sections in the Community
// Edition.
type PolicyLockError struct{ Sections []string }

func (e *PolicyLockError) Error() string {
	return fmt.Sprintf("locking policy settings (%s) requires the Enterprise Edition; use enforcement \"default\"", strings.Join(e.Sections, ", "))
}

// The id is part of what tokens and usage records carry, and is fixed.
var policyPackIDPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,126}[a-z0-9])?$`)

// ValidatePolicy checks a policy document for this edition and returns its
// canonical form and checksum. A document that is not valid gives an
// *agentpolicy.ValidationError, one this edition may not use a
// *PolicyLockError, and one that no agent can follow a *PolicyPackInputError.
func ValidatePolicy(doc []byte) (content, checksum string, err error) {
	p, raw, checksum, err := agentpolicy.ParseCanonical(doc)
	if err != nil {
		return "", "", err
	}
	// Every agent would still enforce the lists.
	if p.MCP != nil && p.MCP.Mode == agentpolicy.ModeLogOnly {
		return "", "", policyPackInvalid("mcp.mode: log_only is not supported yet")
	}
	if locked := p.Locked(); len(locked) > 0 && !config.IsEnterprise() {
		return "", "", &PolicyLockError{Sections: locked}
	}
	return string(raw), checksum, nil
}

// List returns every pack, by name.
func (s *PolicyPackService) List() ([]models.PolicyPack, error) {
	var out []models.PolicyPack
	return out, s.db.Order("name, id").Find(&out).Error
}

// Get returns one pack.
func (s *PolicyPackService) Get(id string) (*models.PolicyPack, error) {
	return getPolicyPack(s.db, id)
}

func getPolicyPack(db *gorm.DB, id string) (*models.PolicyPack, error) {
	var p models.PolicyPack
	err := db.Where("id = ?", id).Take(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrPolicyPackNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// lockPolicyPack reads a pack and locks its row for the rest of tx on
// PostgreSQL (SQLite serializes writers already).
func lockPolicyPack(tx *gorm.DB, id string) (*models.PolicyPack, error) {
	return getPolicyPack(lockRows(tx), id)
}

// lockRows makes a query of tx lock the rows it finds until tx ends.
func lockRows(tx *gorm.DB) *gorm.DB {
	if tx.Dialector.Name() == "postgres" {
		return tx.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return tx
}

func checkPolicyPackText(name, description string) (string, string, error) {
	name, description = strings.TrimSpace(name), strings.TrimSpace(description)
	if name == "" || len(name) > 255 {
		return "", "", policyPackInvalid("name must be 1 to 255 characters")
	}
	if len(description) > 4096 {
		return "", "", policyPackInvalid("description must be at most 4096 characters")
	}
	return name, description, nil
}

// Create adds a pack without a version. It can be assigned once a version
// is published. The id of a deleted pack that had versions is refused, because
// tokens and usage records still name it.
func (s *PolicyPackService) Create(id, name, description string) (*models.PolicyPack, error) {
	if !policyPackIDPattern.MatchString(id) {
		return nil, policyPackInvalid("id must be 1 to 128 lowercase letters, digits, '.', '_' or '-', starting and ending with a letter or digit")
	}
	name, description, err := checkPolicyPackText(name, description)
	if err != nil {
		return nil, err
	}
	p := &models.PolicyPack{ID: id, Name: name, Description: description}
	err = s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(p).Error; err != nil {
			if models.IsUniqueViolation(err) {
				return ErrPolicyPackExists
			}
			return err
		}
		var n int64
		if err := tx.Model(&models.PolicyPackVersion{}).Where("pack_id = ?", id).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrPolicyPackIDUsed
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return p, nil
}

// Update changes a pack's name and description.
func (s *PolicyPackService) Update(id, name, description string) (*models.PolicyPack, error) {
	name, description, err := checkPolicyPackText(name, description)
	if err != nil {
		return nil, err
	}
	res := s.db.Model(&models.PolicyPack{}).Where("id = ?", id).
		Updates(map[string]any{"name": name, "description": description})
	if res.Error != nil {
		return nil, res.Error
	}
	return s.Get(id)
}

// Delete removes a pack. Its versions stay in the database, which reserves
// the id (Create). An assigned pack is refused, so that no assignment ever
// names a pack that is gone.
func (s *PolicyPackService) Delete(id string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		if _, err := lockPolicyPack(tx, id); err != nil {
			return err
		}
		var n int64
		if err := tx.Model(&models.AgentPolicyAssignment{}).Where("pack_id = ?", id).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrPolicyPackAssigned
		}
		return tx.Where("id = ?", id).Delete(&models.PolicyPack{}).Error
	})
}

// Versions lists a pack's versions, newest first, without their content.
func (s *PolicyPackService) Versions(id string) ([]models.PolicyPackVersion, error) {
	if _, err := s.Get(id); err != nil {
		return nil, err
	}
	var out []models.PolicyPackVersion
	return out, s.db.Where("pack_id = ?", id).Omit("content").Order("id DESC").Find(&out).Error
}

// Version returns one version of a pack.
func (s *PolicyPackService) Version(id, version string) (*models.PolicyPackVersion, error) {
	if _, err := s.Get(id); err != nil {
		return nil, err
	}
	return getPolicyPackVersion(s.db, id, version)
}

func getPolicyPackVersion(db *gorm.DB, id, version string) (*models.PolicyPackVersion, error) {
	var v models.PolicyPackVersion
	err := db.Where("pack_id = ? AND version = ?", id, version).Take(&v).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrPolicyPackVersionNotFound
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// Publish stores doc as the pack's next version ("1", "2", ...) and makes
// it current, for its assignments too. confirmed are the agent types for which
// the admin accepts that they do not enforce all that the policy locks, or may
// not work: without one that is needed, the error is a *PolicyConfirmationError.
func (s *PolicyPackService) Publish(id string, doc []byte, publishedBy uint, confirmed ...string) (*models.PolicyPackVersion, error) {
	content, checksum, err := ValidatePolicy(doc)
	if err != nil {
		return nil, err
	}
	var out *models.PolicyPackVersion
	err = s.db.Transaction(func(tx *gorm.DB) error {
		if _, err := lockPolicyPack(tx, id); err != nil {
			return err
		}
		// Versions are never deleted, so the count is the last number given
		// out.
		var n int64
		if err := tx.Model(&models.PolicyPackVersion{}).Where("pack_id = ?", id).Count(&n).Error; err != nil {
			return err
		}
		out = &models.PolicyPackVersion{
			PackID: id, Version: strconv.FormatInt(n+1, 10), Content: content, Checksum: checksum,
			PublishedBy: publishedBy, PublishedAt: time.Now().UTC(),
		}
		if err := tx.Create(out).Error; err != nil {
			return err
		}
		return makeCurrent(tx, out, confirmed)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Rollback makes an earlier version current again, for the pack's
// assignments too. confirmed is as for Publish.
func (s *PolicyPackService) Rollback(id, version string, confirmed ...string) (*models.PolicyPackVersion, error) {
	var out *models.PolicyPackVersion
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if _, err := lockPolicyPack(tx, id); err != nil {
			return err
		}
		v, err := getPolicyPackVersion(tx, id, version)
		if err != nil {
			return err
		}
		// It may have been published under another edition.
		if _, _, err := ValidatePolicy([]byte(v.Content)); err != nil {
			return err
		}
		out = v
		return makeCurrent(tx, v, confirmed)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// makeCurrent puts v in force wherever its pack is assigned.
func makeCurrent(tx *gorm.DB, v *models.PolicyPackVersion, confirmed []string) error {
	var assignments []models.AgentPolicyAssignment
	if err := tx.Where("pack_id = ?", v.PackID).Order("project_id IS NOT NULL, project_id").Find(&assignments).Error; err != nil {
		return err
	}
	if err := checkReplicas(tx, v); err != nil {
		return err
	}
	if err := checkServable(v, assignments); err != nil {
		return err
	}
	if err := checkConfirmed(v, assignments, confirmed); err != nil {
		return err
	}
	if err := tx.Model(&models.PolicyPack{}).Where("id = ?", v.PackID).Update("current_version", v.Version).Error; err != nil {
		return err
	}
	return tx.Model(&models.AgentPolicyAssignment{}).Where("pack_id = ?", v.PackID).
		Updates(map[string]any{"pack_version": v.Version, "checksum": v.Checksum}).Error
}

// checkReplicas refuses a version that a live replica is too old to read: that
// replica would answer its agents with an error, and they would not start.
func checkReplicas(tx *gorm.DB, v *models.PolicyPackVersion) error {
	policy, err := agentpolicy.Parse([]byte(v.Content))
	if err != nil {
		return err
	}
	needed, settings := policy.RequiresStudio()
	if len(settings) == 0 {
		return nil
	}
	nodes, err := cluster.LiveNodes(tx)
	if err != nil {
		return err
	}
	var older []string
	for _, n := range nodes {
		if olderStudio(n.Version, needed) {
			older = append(older, fmt.Sprintf("%s (%s)", n.NodeID, n.Version))
		}
	}
	if len(older) == 0 {
		return nil
	}
	return policyPackInvalid("Nothing was changed, because this policy has settings (%s) that AI Studio before %s cannot read, and these replicas are older: %s. Upgrade them first.",
		strings.Join(settings, ", "), needed, strings.Join(older, ", "))
}

// olderStudio reports whether version is from before release. A
// prerelease counts as its release, and a development build, which has no
// version that can be compared, as current.
func olderStudio(version, release string) bool {
	v, err := semver.NewVersion(version)
	if err != nil {
		return false
	}
	return semver.New(v.Major(), v.Minor(), v.Patch(), "", "").LessThan(semver.MustParse(release))
}

// Assignments lists the assignments of packID (every pack when empty), by
// target: per agent type, the Studio-wide one first.
func (s *PolicyPackService) Assignments(packID string) ([]models.AgentPolicyAssignment, error) {
	q := s.db.Order("agent_type, project_id IS NOT NULL, project_id")
	if packID != "" {
		q = q.Where("pack_id = ?", packID)
	}
	var out []models.AgentPolicyAssignment
	if err := q.Find(&out).Error; err != nil {
		return nil, err
	}
	return out, models.SetCurrentPolicyVersions(s.db, out)
}

// policyTarget selects the assignment of exactly agentType and projectID.
func policyTarget(db *gorm.DB, agentType string, projectID *uint) *gorm.DB {
	db = db.Where("agent_type = ?", agentType)
	if projectID == nil {
		return db.Where("project_id IS NULL")
	}
	return db.Where("project_id = ?", *projectID)
}

// Assign makes packID the policy of agentType Studio-wide (projectID nil),
// of a project (agentType ""), or of agentType in a project, replacing the
// pack assigned there. confirmed is as for Publish.
func (s *PolicyPackService) Assign(agentType string, projectID *uint, packID string, confirmed ...string) (*models.AgentPolicyAssignment, error) {
	change, err := s.Replace(agentType, projectID, packID, nil, confirmed...)
	return change.New, err
}

// PolicyAssignmentChange is an assignment before and after a change. Old is
// nil for a new one, and New for one that was removed.
type PolicyAssignmentChange struct{ Old, New *models.AgentPolicyAssignment }

// Replace is Assign, and also returns the assignment it replaced. If version
// is set, the pack's current version must be that one.
func (s *PolicyPackService) Replace(agentType string, projectID *uint, packID string, version *string, confirmed ...string) (PolicyAssignmentChange, error) {
	var none PolicyAssignmentChange
	if agentType == "" && projectID == nil {
		return none, policyPackInvalid("%v", models.ErrAgentPolicyAssignmentTarget)
	}
	var out PolicyAssignmentChange
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if agentType != "" {
			// Locked, as the project below: a delete of the type at the same
			// time waits, and is then refused.
			db := tx
			if tx.Dialector.Name() == "postgres" {
				db = tx.Clauses(clause.Locking{Strength: "KEY SHARE"})
			}
			if err := requireRow(db, &models.CatalogAgentType{}, agentType, "agent type %q does not exist"); err != nil {
				return err
			}
		}
		if projectID != nil {
			// Locked, so that a delete of the project at the same time waits
			// and removes this assignment too.
			db := tx
			if tx.Dialector.Name() == "postgres" {
				db = tx.Clauses(clause.Locking{Strength: "KEY SHARE"})
			}
			if err := requireRow(db, &models.Project{}, *projectID, "project %d does not exist"); err != nil {
				return err
			}
		}
		pack, err := lockPolicyPack(tx, packID)
		if errors.Is(err, ErrPolicyPackNotFound) {
			return policyPackInvalid("policy pack %q does not exist", packID)
		}
		if err != nil {
			return err
		}
		if version != nil && pack.CurrentVersion != *version {
			return policyPackInvalid("version %q is not the current version of policy pack %q; publish it or roll back to it first", *version, packID)
		}
		if pack.CurrentVersion == "" {
			return policyPackInvalid("policy pack %q has no published version", packID)
		}
		v, err := getPolicyPackVersion(tx, packID, pack.CurrentVersion)
		if err != nil {
			return err
		}
		// Where a version with locks is in force it stays so after a downgrade
		// to Community, but it cannot be put in force anywhere else.
		if _, _, err := ValidatePolicy([]byte(v.Content)); err != nil {
			return err
		}
		if err := checkReplicas(tx, v); err != nil {
			return err
		}
		target := []models.AgentPolicyAssignment{{AgentType: agentType, ProjectID: projectID}}
		if err := checkServable(v, target); err != nil {
			return err
		}
		if err := checkConfirmed(v, target, confirmed); err != nil {
			return err
		}
		var a models.AgentPolicyAssignment
		err = policyTarget(lockRows(tx), agentType, projectID).Take(&a).Error
		switch {
		case err == nil:
			old := a
			out.Old = &old
		case errors.Is(err, gorm.ErrRecordNotFound):
			a = models.AgentPolicyAssignment{AgentType: agentType, ProjectID: projectID}
		case err != nil:
			return err
		}
		if a.PackID != packID && !policyOffered(agentType) {
			return policyNotOffered(agentType)
		}
		a.PackID, a.PackVersion, a.Checksum = packID, v.Version, v.Checksum
		out.New = &a
		err = tx.Save(&a).Error
		if models.IsUniqueViolation(err) {
			return ErrPolicyAssignmentConflict
		}
		return err
	})
	if err != nil {
		return none, err
	}
	return out, nil
}

func requireRow(tx *gorm.DB, model, id any, missing string) error {
	var found []string
	if err := tx.Model(model).Where("id = ?", id).Limit(1).Pluck("id", &found).Error; err != nil {
		return err
	}
	if len(found) == 0 {
		return policyPackInvalid(missing, id)
	}
	return nil
}

// Unassign removes an assignment and returns it as it was then. The next one
// in ResolveAgentPolicy's order, if any, then applies there.
func (s *PolicyPackService) Unassign(id uint) (*models.AgentPolicyAssignment, error) {
	var removed []models.AgentPolicyAssignment
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := lockRows(tx).Where("id = ?", id).Limit(1).Find(&removed).Error; err != nil {
			return err
		}
		if len(removed) == 0 {
			return ErrPolicyAssignmentNotFound
		}
		return tx.Delete(&removed[0]).Error
	})
	if err != nil {
		return nil, err
	}
	return &removed[0], nil
}
