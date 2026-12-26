package models

import (
	"errors"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// App kinds (D1 option D: an agent is an App of kind agent, not a separate
// record). Every App has one; rows from before kinds existed are backfilled
// by BackfillAppKinds.
const (
	AppKindApp           = "app"
	AppKindProjectMember = "project_member"
	AppKindAgent         = "agent"
)

// App owners: the App's user (UserID), or its project (ProjectID), which
// only an agent App may have.
const (
	AppOwnerUser    = "user"
	AppOwnerProject = "project"
)

// Agent App statuses. Revoked is final.
const (
	AgentStatusActive    = "active"
	AgentStatusSuspended = "suspended"
	AgentStatusRevoked   = "revoked"
)

// ErrProjectOwnedAgent refuses moving an agent App its project owns to
// another project, or out of it.
var ErrProjectOwnedAgent = errors.New("this agent belongs to its project: it cannot be moved to another project or unpinned")

// ErrInvalidAppKind is returned for an App whose kind, owner or agent
// fields do not fit together.
var ErrInvalidAppKind = errors.New("invalid App kind")

// IsAgent reports whether the App is an agent App.
func (a *App) IsAgent() bool { return a.Kind == AppKindAgent }

// OwnerUserID is the user who owns the App: its UserID, or 0 for an App
// its project owns (OwnerType project: agent members and project-owned
// agents), whose UserID only records who created it. Code that treats a
// user as the App's owner (its key, its settings, its user's lifecycle)
// reads this, or OwnedBy, or UserOwnedApps, never UserID.
func (a *App) OwnerUserID() uint {
	if a.OwnerType == AppOwnerProject {
		return 0
	}
	return a.UserID
}

// OwnedBy reports whether userID owns the App (OwnerUserID): never for an
// App its project owns, nor for user 0.
func (a *App) OwnedBy(userID uint) bool {
	return userID != 0 && a.OwnerUserID() == userID
}

// UserOwnedApps scopes an apps query to the Apps userID owns (OwnedBy):
// an App its project owns is not its creator's.
func UserOwnedApps(userID uint) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		return db.Where("apps.user_id = ? AND apps.owner_type <> ?", userID, AppOwnerProject)
	}
}

// AgentUsable reports whether calls may be made as the App: true for every
// App that is not an agent, and for an agent only while it is active.
func (a *App) AgentUsable() bool {
	return !a.IsAgent() || a.AgentStatus == AgentStatusActive
}

// normalizeKind fills and checks the kind fields of an App being inserted:
// a member App (ManagedByProject) is a project_member, or an agent owned
// by its project (an agent member), an App without a kind is an app, an
// agent starts active, and only an agent carries agent fields or may be
// owned by its project.
func (a *App) normalizeKind() error {
	if a.ManagedByProject {
		switch {
		case a.Kind == AppKindAgent:
			if a.OwnerType != AppOwnerProject {
				return fmt.Errorf("%w: an agent member App is owned by its project", ErrInvalidAppKind)
			}
		case a.Kind != "" && a.Kind != AppKindProjectMember:
			return fmt.Errorf("%w: a member App is of kind %s or %s", ErrInvalidAppKind, AppKindProjectMember, AppKindAgent)
		default:
			a.Kind = AppKindProjectMember
		}
	}
	switch a.Kind {
	case "":
		a.Kind = AppKindApp
	case AppKindApp, AppKindAgent:
	case AppKindProjectMember:
		if !a.ManagedByProject {
			return fmt.Errorf("%w: only a project membership creates a %s App", ErrInvalidAppKind, AppKindProjectMember)
		}
	default:
		return fmt.Errorf("%w %q: use %s or %s", ErrInvalidAppKind, a.Kind, AppKindApp, AppKindAgent)
	}
	if a.OwnerType == "" {
		a.OwnerType = AppOwnerUser
	}
	switch a.OwnerType {
	case AppOwnerUser:
	case AppOwnerProject:
		if !a.IsAgent() {
			return fmt.Errorf("%w: only an agent App may be owned by a project", ErrInvalidAppKind)
		}
		if a.ProjectID == nil {
			return fmt.Errorf("%w: a project-owned agent needs a project", ErrInvalidAppKind)
		}
	default:
		return fmt.Errorf("%w: owner %q: use %s or %s", ErrInvalidAppKind, a.OwnerType, AppOwnerUser, AppOwnerProject)
	}
	if !a.IsAgent() {
		if a.AgentType != "" || a.AgentStatus != "" || a.MinAssurance != "" || a.MayAssertSubject || a.AssertSubjectPattern != "" {
			return fmt.Errorf("%w: agent fields are only for %s Apps", ErrInvalidAppKind, AppKindAgent)
		}
		return nil
	}
	if a.AgentStatus == "" {
		a.AgentStatus = AgentStatusActive
	}
	if err := ValidateMinAssurance(a.MinAssurance); err != nil {
		return err
	}
	if err := ValidateSubjectPattern(a.AssertSubjectPattern); err != nil {
		return err
	}
	a.AssertSubjectPattern, _ = authidentity.NormalizeSubjectPattern(a.AssertSubjectPattern)
	return ValidateAgentStatus(a.AgentStatus)
}

// ValidateMinAssurance checks an agent's minimum assurance: empty (none) or
// a level of the identity contract (key, jwt, delegated, attested).
func ValidateMinAssurance(s string) error {
	switch authidentity.Assurance(s) {
	case "", authidentity.AssuranceKey, authidentity.AssuranceJWT, authidentity.AssuranceDelegated, authidentity.AssuranceAttested:
		return nil
	}
	return fmt.Errorf("%w: min_assurance %q: use key, jwt, delegated or attested", ErrInvalidAppKind, s)
}

// ValidateSubjectPattern checks the pattern of the subjects an agent may
// assert.
func ValidateSubjectPattern(s string) error {
	if _, err := authidentity.NormalizeSubjectPattern(s); err != nil {
		return &SubjectPatternError{err}
	}
	return nil
}

// SubjectPatternError is an invalid pattern of the subjects an agent may
// assert, one kind of ErrInvalidAppKind: apart, so that the API can say
// which field it is about.
type SubjectPatternError struct{ cause error }

func (e *SubjectPatternError) Error() string { return "invalid pattern: " + e.cause.Error() }

// Is reports an invalid pattern as ErrInvalidAppKind.
func (e *SubjectPatternError) Is(target error) bool { return target == ErrInvalidAppKind }

// SubjectAssertion is which subjects an agent App may assert
// (App.MayAssertSubject, App.AssertSubjectPattern).
type SubjectAssertion struct {
	May     bool
	Pattern string
}

// SetAppSubjectAssertion writes which subjects an agent App may assert, the
// given values only: App.Update leaves both columns alone. It returns what was
// stored until this write and what is now. The write holds only while the
// former still is (as in ChangeAgentStatus), so of two changes at once each
// returns its own.
func SetAppSubjectAssertion(db *gorm.DB, appID uint, may *bool, pattern *string) (was, is SubjectAssertion, err error) {
	if pattern != nil {
		p, err := authidentity.NormalizeSubjectPattern(*pattern)
		if err != nil {
			return was, is, &SubjectPatternError{err}
		}
		pattern = &p
	}
	for range agentStatusAttempts {
		var app App
		if err := db.Select("id", "kind", "may_assert_subject", "assert_subject_pattern").First(&app, appID).Error; err != nil {
			return was, is, err
		}
		if !app.IsAgent() {
			return was, is, fmt.Errorf("%w: App %d is not an agent", ErrInvalidAppKind, appID)
		}
		was = SubjectAssertion{May: app.MayAssertSubject, Pattern: app.AssertSubjectPattern}
		is = was
		if may != nil {
			is.May = *may
		}
		if pattern != nil {
			is.Pattern = *pattern
		}
		if is == was {
			return was, is, nil
		}
		res := db.Model(&App{}).Where("id = ? AND may_assert_subject = ? AND assert_subject_pattern = ?", appID, was.May, was.Pattern).
			Updates(map[string]any{"may_assert_subject": is.May, "assert_subject_pattern": is.Pattern})
		if res.Error != nil {
			return was, is, res.Error
		}
		if res.RowsAffected == 1 {
			return was, is, nil
		}
	}
	return was, is, fmt.Errorf("which subjects agent App %d may assert kept changing; try again", appID)
}

// ValidateAgentStatus checks an agent status value.
func ValidateAgentStatus(s string) error {
	switch s {
	case AgentStatusActive, AgentStatusSuspended, AgentStatusRevoked:
		return nil
	}
	return fmt.Errorf("%w: agent status %q: use %s, %s or %s", ErrInvalidAppKind, s, AgentStatusActive, AgentStatusSuspended, AgentStatusRevoked)
}

// ErrAgentRevoked refuses any status change of a revoked agent.
var ErrAgentRevoked = errors.New("this agent is revoked: create a new agent instead")

// SetAgentStatus moves an agent App to status (ChangeAgentStatus).
func SetAgentStatus(db *gorm.DB, appID uint, status string) error {
	_, err := ChangeAgentStatus(db, appID, status)
	return err
}

// agentStatusAttempts bounds ChangeAgentStatus's retries when other writers
// keep changing the status under it.
const agentStatusAttempts = 5

// ChangeAgentStatus moves an agent App to status: active and suspended swap,
// and revoked is final. It writes agent_status and updated_at, and returns
// the status it replaced, which equals status when nothing changed. The
// write matches the status it read, so of two concurrent callers only one
// is told it made the change.
func ChangeAgentStatus(db *gorm.DB, appID uint, status string) (previous string, err error) {
	if err := ValidateAgentStatus(status); err != nil {
		return "", err
	}
	for range agentStatusAttempts {
		var app App
		if err := db.Select("id", "kind", "agent_status").First(&app, appID).Error; err != nil {
			return "", err
		}
		if !app.IsAgent() {
			return "", fmt.Errorf("%w: App %d is not an agent", ErrInvalidAppKind, appID)
		}
		if app.AgentStatus == AgentStatusRevoked && status != AgentStatusRevoked {
			return "", ErrAgentRevoked
		}
		// updated_at moves with the status (e3gb): the edges' incremental
		// credential sync reads Apps changed since its watermark.
		res := db.Model(&App{}).Where("id = ? AND agent_status = ?", appID, app.AgentStatus).
			UpdateColumns(map[string]interface{}{"agent_status": status, "updated_at": time.Now()})
		if res.Error != nil {
			return "", res.Error
		}
		if res.RowsAffected == 1 {
			return app.AgentStatus, nil
		}
	}
	return "", fmt.Errorf("the status of agent App %d kept changing; try again", appID)
}

// BackfillAppKinds gives the Apps written before kinds existed theirs:
// member Apps become project_member (runs every start; touches only member
// Apps still marked app, which only an older build writes; agent members
// keep kind agent).
func BackfillAppKinds(db *gorm.DB) error {
	return db.Model(&App{}).Unscoped().Where("managed_by_project = ? AND kind = ?", true, AppKindApp).
		UpdateColumn("kind", AppKindProjectMember).Error
}
