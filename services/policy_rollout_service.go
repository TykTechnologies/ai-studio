package services

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Staged rollouts (Enterprise, TAS-113): the members of some teams get a new
// version of a pack first, whichever assignment brings them the pack. Everyone
// else stays on the current version until the rollout is completed. It ends
// when it is completed or cancelled, with a rollback, and with its pack.
//
// Every change of a rollout locks the pack's row first, and changes the pack's
// updated_at, which is the time that signed tool rules say they are from
// (services/toolrules): those from after the change replace those from before,
// also when they have the lower version.

var (
	ErrPolicyRolloutNotFound = errors.New("policy rollout not found")
	ErrPolicyRolloutEnded    = errors.New("the rollout has ended already")
)

// PolicyRolloutActiveError refuses a new version while another one is being
// rolled out: it would end somebody else's rollout.
type PolicyRolloutActiveError struct{ Rollout models.PolicyRollout }

func (e *PolicyRolloutActiveError) Error() string {
	return "a version of this policy pack is being rolled out; complete or cancel that first"
}

// Rollouts lists the rollouts of a pack, newest first.
func (s *PolicyPackService) Rollouts(packID string) ([]models.PolicyRollout, error) {
	if _, err := s.Get(packID); err != nil {
		return nil, err
	}
	out := []models.PolicyRollout{}
	return out, s.db.Where("pack_id = ?", packID).Order("id DESC").Find(&out).Error
}

// StartRollout stores doc as the pack's next version, and gives it to the
// members of groups. The checks are those of Publish, for all assignments of
// the pack: any of them can bring it to a member. confirmed is as for Publish.
func (s *PolicyPackService) StartRollout(id string, doc []byte, groups []uint, by uint, confirmed ...string) (*models.PolicyRollout, error) {
	content, checksum, err := ValidatePolicy(doc)
	if err != nil {
		return nil, err
	}
	groups = slices.Clone(groups)
	slices.Sort(groups)
	groups = slices.Compact(groups)
	if len(groups) == 0 {
		return nil, policyPackInvalid("name the teams that get the version first")
	}
	var out *models.PolicyRollout
	err = s.db.Transaction(func(tx *gorm.DB) error {
		// A delete of a team at the same time waits, and is then refused.
		var found []uint
		if err := lockRowsFor(tx, "SHARE").Model(&models.Group{}).Where("id IN ?", groups).Order("id").Pluck("id", &found).Error; err != nil {
			return err
		}
		for _, g := range groups {
			if !slices.Contains(found, g) {
				return policyPackInvalid("team %d does not exist", g)
			}
		}
		pack, err := lockPolicyPack(tx, id)
		if err != nil {
			return err
		}
		if err := noActiveRollout(tx, id); err != nil {
			return err
		}
		if pack.CurrentVersion == "" {
			return policyPackInvalid("policy pack %q has no published version that the other teams could stay on; publish this one for everyone", id)
		}
		v, err := addVersion(tx, id, content, checksum, by)
		if err != nil {
			return err
		}
		if err := checkReplicasRollOut(tx); err != nil {
			return err
		}
		if err := checkEverywhere(tx, v, confirmed); err != nil {
			return err
		}
		out = &models.PolicyRollout{PackID: id, Version: v.Version, GroupIDs: groups, State: models.PolicyRolloutActive,
			CreatedBy: by, CreatedAt: v.PublishedAt}
		if err := tx.Create(out).Error; err != nil {
			return err
		}
		return touchPolicyPack(tx, id)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CompleteRollout makes the version of an active rollout the current one, for
// everyone. confirmed is as for Publish: the pack may have been assigned
// elsewhere since the start.
func (s *PolicyPackService) CompleteRollout(id string, rollout, by uint, confirmed ...string) (before, after *models.PolicyRollout, err error) {
	return s.endRollout(id, rollout, models.PolicyRolloutCompleted, by, func(tx *gorm.DB, r models.PolicyRollout) error {
		v, err := getPolicyPackVersion(tx, id, r.Version)
		if err != nil {
			return err
		}
		// It may have been stored under another edition.
		if _, _, err := ValidatePolicy([]byte(v.Content)); err != nil {
			return err
		}
		return makeCurrent(tx, v, confirmed)
	})
}

// CancelRollout ends an active rollout: its teams go back to the current
// version. Its version stays in the pack's history.
func (s *PolicyPackService) CancelRollout(id string, rollout, by uint) (before, after *models.PolicyRollout, err error) {
	return s.endRollout(id, rollout, models.PolicyRolloutCancelled, by, func(tx *gorm.DB, _ models.PolicyRollout) error {
		return touchPolicyPack(tx, id)
	})
}

func (s *PolicyPackService) endRollout(id string, rollout uint, state string, by uint, apply func(*gorm.DB, models.PolicyRollout) error) (before, after *models.PolicyRollout, err error) {
	err = s.db.Transaction(func(tx *gorm.DB) error {
		if _, err := lockPolicyPack(tx, id); err != nil {
			return err
		}
		var r models.PolicyRollout
		err := tx.Where("id = ? AND pack_id = ?", rollout, id).Take(&r).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrPolicyRolloutNotFound
		}
		if err != nil {
			return err
		}
		if r.State != models.PolicyRolloutActive {
			return ErrPolicyRolloutEnded
		}
		if err := apply(tx, r); err != nil {
			return err
		}
		old := r
		before, after = &old, &r
		return saveEnded(tx, &r, state, by)
	})
	if err != nil {
		return nil, nil, err
	}
	return before, after, nil
}

// endActiveRollout ends the pack's active rollout, if there is one, and returns
// it: completed if everyone gets its version now, otherwise cancelled. tx has
// the pack's lock.
func endActiveRollout(tx *gorm.DB, packID, newVersion string, by uint) (*models.PolicyRollout, error) {
	r, err := activeRollout(tx, packID)
	if err != nil || r == nil {
		return nil, err
	}
	state := models.PolicyRolloutCancelled
	if r.Version == newVersion {
		state = models.PolicyRolloutCompleted
	}
	return r, saveEnded(tx, r, state, by)
}

func saveEnded(tx *gorm.DB, r *models.PolicyRollout, state string, by uint) error {
	now := time.Now().UTC()
	r.State, r.EndedBy, r.EndedAt = state, by, &now
	return tx.Select("state", "ended_by", "ended_at").Updates(r).Error
}

// activeRollout returns the pack's active rollout, nil if there is none.
func activeRollout(tx *gorm.DB, packID string) (*models.PolicyRollout, error) {
	rs, err := models.ActivePolicyRollouts(tx.Where("pack_id = ?", packID))
	if err != nil || len(rs) == 0 {
		return nil, err
	}
	return &rs[0], nil
}

func noActiveRollout(tx *gorm.DB, packID string) error {
	r, err := activeRollout(tx, packID)
	if err != nil || r == nil {
		return err
	}
	return &PolicyRolloutActiveError{Rollout: *r}
}

// touchPolicyPack records a change of the pack that leaves its row as it is.
func touchPolicyPack(tx *gorm.DB, id string) error {
	return tx.Model(&models.PolicyPack{}).Where("id = ?", id).Update("updated_at", time.Now()).Error
}

// checkReplicasRollOut refuses a rollout while a live replica does not know
// them: it would give the teams the current version.
func checkReplicasRollOut(tx *gorm.DB) error {
	older, err := olderReplicas(tx, rolloutFormat)
	if err != nil || len(older) == 0 {
		return err
	}
	return policyPackInvalid("Nothing was changed, because these replicas are too old for a rollout by team: %s. Upgrade AI Studio there first.", strings.Join(older, ", "))
}

// rolloutFormat is the agentpolicy.Format from which a build knows rollouts.
const rolloutFormat = 2

// groupInRollout says whether an active rollout names the team.
func groupInRollout(tx *gorm.DB, group uint) (bool, error) {
	rs, err := models.ActivePolicyRollouts(tx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(rs, func(r models.PolicyRollout) bool { return slices.Contains(r.GroupIDs, group) }), nil
}

// ErrGroupInRollout refuses to delete a team that gets a policy version first.
var ErrGroupInRollout = errors.New("the team is part of a policy pack's rollout; complete or cancel that first")
