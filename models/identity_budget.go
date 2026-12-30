package models

import (
	"errors"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// Scopes of an IdentityBudget.
const (
	// IdentityBudgetUser is a Studio user's budget across every App and
	// project; the key is the user id. It counts the requests made for that
	// verified user (identity_user_id), never the Apps the user owns.
	IdentityBudgetUser = "user"
	// IdentityBudgetAgentType is an agent type's budget; the key is the
	// agent type id, such as claude_code. It counts verified agent types only.
	IdentityBudgetAgentType = "agent_type"
)

// IdentityBudget is the budget of one signed-in user or one agent type
// (Enterprise, TAS-121), enforced on Microgateways. No row is no budget, and
// an amount of 0 allows nothing. An agent's own budget is its App's.
//
// No gorm.Model: a row is deleted outright, so a soft-deleted one never
// blocks the unique index.
type IdentityBudget struct {
	ID    uint   `json:"id" gorm:"primaryKey"`
	Scope string `json:"scope" gorm:"size:16;not null;uniqueIndex:idx_identity_budgets_scope_key,priority:1"`
	Key   string `json:"key" gorm:"column:identity_key;size:255;not null;uniqueIndex:idx_identity_budgets_scope_key,priority:2"`
	// Amount is the budget per period, in dollars.
	Amount          float64    `json:"amount" gorm:"not null"`
	BudgetPeriod    string     `json:"budget_period" gorm:"size:16;not null;default:''"` // budget.PeriodKind; "" is monthly
	BudgetStartDate *time.Time `json:"budget_start_date"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// ListIdentityBudgets returns every identity budget, by scope and key.
func ListIdentityBudgets(db *gorm.DB) ([]IdentityBudget, error) {
	var out []IdentityBudget
	err := db.Order("scope, identity_key").Find(&out).Error
	return out, err
}

// GetIdentityBudget returns the budget of scope and key, or nil.
func GetIdentityBudget(db *gorm.DB, scope, key string) (*IdentityBudget, error) {
	var b IdentityBudget
	err := db.Where("scope = ? AND identity_key = ?", scope, key).First(&b).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// SaveIdentityBudget creates the budget of b's scope and key, or replaces its
// amount, period and start date.
func SaveIdentityBudget(db *gorm.DB, b *IdentityBudget) error {
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "scope"}, {Name: "identity_key"}},
		DoUpdates: clause.AssignmentColumns([]string{"amount", "budget_period", "budget_start_date", "updated_at"}),
	}).Create(b).Error
}

// DeleteIdentityBudget deletes the budget of scope and key with its settings
// (BudgetBehaviour) and BudgetLogOnlyHits, and reports whether there was one.
func DeleteIdentityBudget(db *gorm.DB, scope, key string) (bool, error) {
	found := false
	err := db.Transaction(func(tx *gorm.DB) error {
		b, err := GetIdentityBudget(tx, scope, key)
		if err != nil || b == nil {
			return err
		}
		for _, of := range []any{&BudgetBehaviour{}, &BudgetLogOnlyHit{}} {
			if err := tx.Where("scope = ? AND scope_id = ?", BudgetScopeIdentity, b.ID).Delete(of).Error; err != nil {
				return err
			}
		}
		res := tx.Delete(b)
		found = res.RowsAffected > 0
		return res.Error
	})
	return found && err == nil, err
}

// DeleteUserIdentityBudget deletes a user's budget, with the user.
func DeleteUserIdentityBudget(db *gorm.DB, userID uint) error {
	_, err := DeleteIdentityBudget(db, IdentityBudgetUser, strconv.FormatUint(uint64(userID), 10))
	return err
}

// BudgetIdentity is who a record counts towards in identity budgets: the
// verified Studio user (0: none) and the verified agent type ("": none). A
// personal key and a project member's key name their user, other App keys name
// none, and an asserted or declared subject or agent type never counts. Nor
// does one of the gateway's own calls: a guardrail's judge call has the
// identity of the request it judged but counts towards the judge LLM only.
func (r *LLMChatRecord) BudgetIdentity() (userID uint, agentType string) {
	if r.InteractionType.OwnCall() {
		return 0, ""
	}
	if r.IdentityUserID != nil && r.SubjectVerification == string(authidentity.VerificationVerified) {
		userID = *r.IdentityUserID
	}
	switch authidentity.AgentTypeSource(r.AgentTypeSource) {
	case authidentity.AgentTypeRegistry, authidentity.AgentTypeToken:
		agentType = r.AgentTypeID
	}
	return userID, agentType
}

// IdentityBudgetRecords are the conditions of the llm_chat_records rows that
// count towards budgets of scope, and the column holding their key: the rows
// BudgetIdentity gives a user or agent type for. The first condition is also
// the predicate of the scope's index (ChatRecordIdentityUserIndex,
// ChatRecordAgentTypeIndex).
func IdentityBudgetRecords(scope string) (column, where string) {
	notOwn := " AND " + NotOwnCallSQL("")
	if scope == IdentityBudgetAgentType {
		return "agent_type_id", "agent_type_id <> '' AND agent_type_source IN ('" +
			string(authidentity.AgentTypeRegistry) + "', '" + string(authidentity.AgentTypeToken) + "')" + notOwn
	}
	return "identity_user_id", "identity_user_id IS NOT NULL AND subject_verification = '" + string(authidentity.VerificationVerified) + "'" + notOwn
}
