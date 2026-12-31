package models

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// How budgets behave when they fill up (Enterprise, TAS-113 and TAS-115).

// BudgetScope is whose budget a BudgetBehaviour is about.
type BudgetScope string

const (
	BudgetScopeApp           BudgetScope = "app"            // App.ID
	BudgetScopeLLM           BudgetScope = "llm"            // LLM.ID
	BudgetScopeTeam          BudgetScope = "team"           // Group.ID
	BudgetScopeProject       BudgetScope = "project"        // Project.ID
	BudgetScopeProjectMember BudgetScope = "project_member" // ProjectMember.ID
	BudgetScopeIdentity      BudgetScope = "identity"       // IdentityBudget.ID
)

const (
	// BudgetModeEnforce refuses requests over the budget; BudgetModeLogOnly
	// only records that it would have (BudgetLogOnlyHit).
	BudgetModeEnforce = "enforce"
	BudgetModeLogOnly = "log_only"

	// BudgetActionBlock refuses requests; BudgetActionDowngrade sends them to
	// a cheaper model.
	BudgetActionBlock     = "block"
	BudgetActionDowngrade = "downgrade"
)

// ErrBudgetModeScope refuses a mode for a team or project, which have an
// enforcement setting already (TeamBudget, Project).
var ErrBudgetModeScope = errors.New("team and project budgets have an enforcement setting; a budget mode does not apply to them")

// BudgetExhaustion is what happens once a budget or cap is used up. Like a
// budget, an amount has no currency: it is in that of the spend.
type BudgetExhaustion struct {
	Action string `json:"action" gorm:"size:16;not null;default:'block'"`
	// Model and HardLimit are for a downgrade: the model used instead, and the
	// amount at which requests are refused after all.
	Model     string   `json:"model" gorm:"size:255;not null;default:''"`
	HardLimit *float64 `json:"hard_limit,omitempty"`
}

// ErrBudgetExhaustion refuses a BudgetExhaustion that is not one.
var ErrBudgetExhaustion = errors.New("invalid action for a used-up budget")

// Check checks e for a budget or cap of amount, nil for one without an amount, and
// puts it in its stored form.
func (e *BudgetExhaustion) Check(amount *float64) error {
	switch e.Action {
	case "", BudgetActionBlock:
		*e = BudgetExhaustion{Action: BudgetActionBlock}
		return nil
	case BudgetActionDowngrade:
	default:
		return fmt.Errorf("%w: action %q must be %s or %s", ErrBudgetExhaustion, e.Action, BudgetActionBlock, BudgetActionDowngrade)
	}
	e.Model = strings.TrimSpace(e.Model)
	switch h := e.HardLimit; {
	case e.Model == "" || len(e.Model) > 255:
		return fmt.Errorf("%w: %s needs the model to use instead, of at most 255 characters", ErrBudgetExhaustion, BudgetActionDowngrade)
	case h == nil || !(*h > 0) || math.IsInf(*h, 0):
		return fmt.Errorf("%w: %s needs a hard limit above 0, from which requests are refused", ErrBudgetExhaustion, BudgetActionDowngrade)
	case amount != nil && *h <= *amount:
		return fmt.Errorf("%w: the hard limit must be higher than the budget or cap", ErrBudgetExhaustion)
	}
	return nil
}

// BudgetBehaviour changes how one budget behaves. Without a row it alerts and
// refuses as it always did.
type BudgetBehaviour struct {
	ID      uint        `json:"id" gorm:"primaryKey"`
	Scope   BudgetScope `json:"scope" gorm:"size:16;not null;uniqueIndex:idx_budget_behaviours_scope,priority:1"`
	ScopeID uint        `json:"scope_id" gorm:"not null;uniqueIndex:idx_budget_behaviours_scope,priority:2"`
	// Thresholds are the percentages that alert; empty is the default.
	Thresholds []int `json:"thresholds" gorm:"type:text;serializer:json"`
	// Mode is "" for the default, BudgetModeEnforce, and always for a team or
	// project.
	Mode string `json:"mode" gorm:"size:16;not null;default:''"`
	BudgetExhaustion
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName pins the table name.
func (BudgetBehaviour) TableName() string { return "budget_behaviours" }

// BeforeSave refuses a mode where none applies.
func (b *BudgetBehaviour) BeforeSave(*gorm.DB) error {
	if b.Mode != "" && (b.Scope == BudgetScopeTeam || b.Scope == BudgetScopeProject) {
		return ErrBudgetModeScope
	}
	return nil
}

// LatestProjectMembers is the query for app_id and member_id of each App that has
// the budget of a project member: its latest membership in its project, as the
// budget check takes it.
func LatestProjectMembers(db *gorm.DB) *gorm.DB {
	return db.Model(&App{}).Joins("JOIN project_members m ON m.app_id = apps.id AND m.project_id = apps.project_id").
		Where("apps.managed_by_project = ? AND apps.monthly_budget IS NOT NULL", true).
		Select("apps.id AS app_id, MAX(m.id) AS member_id").Group("apps.id")
}

// ReadAppBudgetModes sets BudgetLogOnly of apps, with at most two queries for all
// of them. A member App's own budget is that of the latest membership.
func ReadAppBudgetModes(db *gorm.DB, apps ...*App) error {
	var own, member []uint
	for _, a := range apps {
		if a.MonthlyBudget == nil {
			continue
		}
		if a.ManagedByProject {
			member = append(member, a.ID)
		} else {
			own = append(own, a.ID)
		}
	}
	logOnly := map[uint]bool{}
	read := func(q *gorm.DB, column string) error {
		var ids []uint
		err := q.Pluck(column, &ids).Error
		for _, id := range ids {
			logOnly[id] = true
		}
		return err
	}
	if len(own) > 0 {
		if err := read(db.Model(&BudgetBehaviour{}).Where("mode = ? AND scope = ? AND scope_id IN ?", BudgetModeLogOnly, BudgetScopeApp, own), "scope_id"); err != nil {
			return err
		}
	}
	if len(member) > 0 {
		latest := LatestProjectMembers(db).Where("apps.id IN ?", member)
		if err := read(db.Table("(?) AS latest", latest).Joins("JOIN budget_behaviours b ON b.scope = ? AND b.scope_id = latest.member_id AND b.mode = ?",
			BudgetScopeProjectMember, BudgetModeLogOnly), "latest.app_id"); err != nil {
			return err
		}
	}
	for _, a := range apps {
		on := logOnly[a.ID]
		a.BudgetLogOnly = &on
	}
	return nil
}

// Scopes of a SessionCap.
const (
	SessionCapProject   = "project"    // Project.ID, in decimal
	SessionCapAgentType = "agent_type" // CatalogAgentType.ID
)

// SessionCap limits what one coding session may spend, as protection against
// runaways: the client names its session and autonomy class, so a cap only
// ever adds to the budgets, and never raises one.
type SessionCap struct {
	ID      uint   `json:"id" gorm:"primaryKey"`
	Scope   string `json:"scope" gorm:"size:16;not null;uniqueIndex:idx_session_caps_scope,priority:1"`
	ScopeID string `json:"scope_id" gorm:"size:64;not null;uniqueIndex:idx_session_caps_scope,priority:2"`
	// AutonomyClass is "", the cap for every session, or AutonomyAutonomous, one
	// that counts for those sessions beside it. The client names the class, so both
	// apply: naming another never gives more than the cap for every session.
	AutonomyClass Autonomy `json:"autonomy_class" gorm:"size:16;not null;default:'';uniqueIndex:idx_session_caps_scope,priority:3"`
	Amount        float64  `json:"amount" gorm:"not null"`
	BudgetExhaustion
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName pins the table name.
func (SessionCap) TableName() string { return "session_caps" }

// ErrSessionCap refuses a session cap that is not one.
var ErrSessionCap = errors.New("invalid session cap")

// Validate checks everything but whether the project or agent type exists.
func (c *SessionCap) Validate() error {
	switch {
	case c.Scope != SessionCapProject && c.Scope != SessionCapAgentType, c.ScopeID == "":
		return fmt.Errorf("%w: it needs a project or an agent type", ErrSessionCap)
	case !(c.Amount > 0) || math.IsInf(c.Amount, 0):
		return fmt.Errorf("%w: the amount must be a number above 0; remove the cap to have none", ErrSessionCap)
	case c.AutonomyClass != "" && c.AutonomyClass != AutonomyAutonomous:
		return fmt.Errorf("%w: a cap is for every session, or for the %s ones", ErrSessionCap, AutonomyAutonomous)
	}
	if err := c.BudgetExhaustion.Check(&c.Amount); err != nil {
		return fmt.Errorf("%w: %w", ErrSessionCap, err)
	}
	return nil
}

// BeforeSave refuses an invalid cap, whoever writes it.
func (c *SessionCap) BeforeSave(*gorm.DB) error { return c.Validate() }

// SessionCapSet is the caps of one project or agent type in an audit record:
// "any" is the amount for every session, "autonomous" that for those, each with the
// cheaper model and the hard limit of a downgrade. It has no table.
type SessionCapSet struct {
	SessionCaps JSONMap `gorm:"type:text"`
}

// NewSessionCapSet is the set of caps.
func NewSessionCapSet(caps []SessionCap) *SessionCapSet {
	set := &SessionCapSet{SessionCaps: JSONMap{}}
	for _, c := range caps {
		class := cmp.Or(string(c.AutonomyClass), "any")
		set.SessionCaps[class] = c.Amount
		if c.Action == BudgetActionDowngrade {
			set.SessionCaps[class] = map[string]any{"amount": c.Amount, "action": c.Action, "model": c.Model, "hard_limit": c.HardLimit}
		}
	}
	return set
}

// DeleteSessionCaps removes the caps of one project or agent type.
func DeleteSessionCaps(db *gorm.DB, scope, scopeID string) error {
	return db.Session(&gorm.Session{NewDB: true}).Where("scope = ? AND scope_id = ?", scope, scopeID).Delete(&SessionCap{}).Error
}

// BudgetLogOnlyHit counts the requests a log-only budget would have refused in
// one budget period.
type BudgetLogOnlyHit struct {
	Scope       BudgetScope `json:"scope" gorm:"primaryKey;size:16"`
	ScopeID     uint        `json:"scope_id" gorm:"primaryKey;autoIncrement:false"`
	PeriodStart time.Time   `json:"period_start" gorm:"primaryKey"`
	Count       int64       `json:"count" gorm:"not null;default:0"`
	FirstSeenAt time.Time   `json:"first_seen_at" gorm:"not null"`
	LastSeenAt  time.Time   `json:"last_seen_at" gorm:"not null"`
}

// TableName pins the table name.
func (BudgetLogOnlyHit) TableName() string { return "budget_log_only_hits" }
