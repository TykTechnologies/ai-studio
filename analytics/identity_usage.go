package analytics

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The dimensions IdentityUsage groups by, in the identity contract's field
// names (section 9).
const (
	IdentityGroupAgent     = "agent_id"      // the agent App
	IdentityGroupUser      = "user_id"       // the Studio user the subject resolved to (identity_user_id)
	IdentityGroupAgentType = "agent_type_id" // the agent type, such as claude_code
	// IdentityGroupCatalogType is the agent type as the catalog lists it. A
	// call keeps the id its client declared: agent_type_id reports acme-bot
	// and acme_bot apart, this group reports both as acme_bot.
	IdentityGroupCatalogType = "catalog_agent_type"
)

// identityGroupColumns maps a dimension to its chat record column. The
// contract's user_id is identity_user_id: the record's user_id column is
// the App owner.
var identityGroupColumns = map[string]string{
	IdentityGroupAgent:     "agent_id",
	IdentityGroupUser:      "identity_user_id",
	IdentityGroupAgentType: "agent_type_id",

	IdentityGroupCatalogType: "agent_type_id",
}

// ValidIdentityGroup reports whether g is a dimension IdentityUsage groups by.
func ValidIdentityGroup(g string) bool {
	_, ok := identityGroupColumns[g]
	return ok
}

// IdentityUsageFilter narrows IdentityUsage to records of one agent App,
// user (identity_user_id), agent type, agent type source and App; nil means
// any. AgentTypeID also finds the declared ids the catalog lists as it
// (WhereAgentType). AgentTypeSource keeps a report to verified agent types (registry or
// token): a declared one is the client's own claim.
type IdentityUsageFilter struct {
	AgentID         *uint
	UserID          *uint
	AgentTypeID     *string
	AgentTypeSource *string
	AppID           *uint
}

// IdentityUsageRow is the traffic of one value of the dimension in one
// currency. Key is nil for records without the dimension (a non-agent App,
// no resolved user, no agent type, or a row older than the columns). Cost is
// in currency units.
type IdentityUsageRow struct {
	Key            *string `json:"key"`
	Currency       string  `json:"currency"`
	Requests       int64   `json:"requests"`
	PromptTokens   int64   `json:"prompt_tokens"`
	ResponseTokens int64   `json:"response_tokens"`
	TotalTokens    int64   `json:"total_tokens"`
	Cost           float64 `json:"cost"`
}

// identityUsageMaxRows caps a report: agent types are declared by clients,
// so a dimension can have any number of values. The most expensive are
// kept.
var identityUsageMaxRows = 1000

// IdentityUsage is chat-record traffic grouped by one identity dimension.
// Truncated is set when there were more rows than a report holds (the most
// expensive are kept): narrow the window or filter.
type IdentityUsage struct {
	GroupBy   string             `json:"group_by"`
	Rows      []IdentityUsageRow `json:"rows"`
	Truncated bool               `json:"truncated,omitempty"`
}

// GetIdentityUsage reports chat-record traffic between startDate and endDate
// grouped by groupBy (an Identity* dimension) and currency, most expensive
// first, narrowed by f, at most identityUsageMaxRows rows. Edge traffic is included: the pulse carries the
// identity context. Guardrail judge calls are left out: they have the
// identity of the request they judged, but are the judge LLM's spend.
func GetIdentityUsage(db *gorm.DB, startDate, endDate time.Time, groupBy string, f IdentityUsageFilter) (*IdentityUsage, error) {
	col, ok := identityGroupColumns[groupBy]
	if !ok {
		return nil, fmt.Errorf("identity usage: unknown group_by %q", groupBy)
	}
	q := db.Model(&models.LLMChatRecord{}).
		Where("time_stamp >= ? AND time_stamp < ?", startDate, endDate).
		Where("(interaction_type IS NULL OR interaction_type <> ?)", models.GuardrailJudgeInteraction)
	if f.AgentID != nil {
		q = q.Where("agent_id = ?", *f.AgentID)
	}
	if f.UserID != nil {
		q = q.Where("identity_user_id = ?", *f.UserID)
	}
	if f.AgentTypeID != nil {
		var err error
		if q, err = WhereAgentType(q, *f.AgentTypeID); err != nil {
			return nil, err
		}
	}
	if f.AgentTypeSource != nil {
		q = q.Where("agent_type_source = ?", *f.AgentTypeSource)
	}
	if f.AppID != nil {
		q = q.Where("app_id = ?", *f.AppID)
	}

	var rows []struct {
		GroupKey       *string
		Declared       bool
		Currency       string
		Requests       int64
		PromptTokens   int64
		ResponseTokens int64
		TotalTokens    int64
		Cost           float64
	}
	// An empty agent type is no agent type; the ids are never 0.
	key := col
	if col == "agent_type_id" {
		key = "NULLIF(agent_type_id, '')"
	}
	// Only a declared id can differ from the catalog's.
	declared := "FALSE"
	if groupBy == IdentityGroupCatalogType {
		declared = "COALESCE(agent_type_source = '" + string(authidentity.AgentTypeDeclared) + "', FALSE)"
	}
	if err := q.
		Select("CAST(" + key + " AS VARCHAR(255)) AS group_key, " + declared + " AS declared, currency, COUNT(*) AS requests, " +
			"COALESCE(SUM(prompt_tokens), 0) AS prompt_tokens, COALESCE(SUM(response_tokens), 0) AS response_tokens, " +
			"COALESCE(SUM(total_tokens), 0) AS total_tokens, COALESCE(SUM(cost), 0) AS cost").
		Group("group_key, declared, currency").
		Order("cost DESC, group_key").
		Limit(identityUsageMaxRows + 1).
		Find(&rows).Error; err != nil {
		return nil, err
	}

	out := &IdentityUsage{GroupBy: groupBy}
	if len(rows) > identityUsageMaxRows {
		rows, out.Truncated = rows[:identityUsageMaxRows], true
	}
	out.Rows = make([]IdentityUsageRow, 0, len(rows))
	byType := map[[2]string]int{} // catalog type and currency to its row
	for _, r := range rows {
		currency := r.Currency
		if currency == "" {
			currency = "USD"
		}
		if groupBy == IdentityGroupCatalogType {
			id := "" // no agent type, or a declared one that names none
			if r.GroupKey != nil {
				id = *r.GroupKey
			}
			if r.Declared {
				id = DeclaredAgentTypeID(id)
			}
			if r.GroupKey = &id; id == "" {
				r.GroupKey = nil
			}
			if i, ok := byType[[2]string{id, currency}]; ok {
				row := &out.Rows[i]
				row.Requests += r.Requests
				row.PromptTokens += r.PromptTokens
				row.ResponseTokens += r.ResponseTokens
				row.TotalTokens += r.TotalTokens
				row.Cost += r.Cost / recordedCostScale
				continue
			}
			byType[[2]string{id, currency}] = len(out.Rows)
		}
		out.Rows = append(out.Rows, IdentityUsageRow{
			Key: r.GroupKey, Currency: currency, Requests: r.Requests, PromptTokens: r.PromptTokens,
			ResponseTokens: r.ResponseTokens, TotalTokens: r.TotalTokens, Cost: r.Cost / recordedCostScale,
		})
	}
	slices.SortStableFunc(out.Rows, func(a, b IdentityUsageRow) int { return cmp.Compare(b.Cost, a.Cost) })
	return out, nil
}
