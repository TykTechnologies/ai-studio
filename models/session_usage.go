package models

import (
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// SessionUsage is the usage of one session in one currency, its sub-agents'
// own sessions included.
type SessionUsage struct {
	WorkUnitID       uint
	Currency         string
	Calls            int64
	PromptTokens     int64
	ResponseTokens   int64
	CacheWriteTokens int64
	CacheReadTokens  int64
	TotalTokens      int64
	// ReasoningTokens is part of ResponseTokens, counting only the calls
	// whose vendor reported it.
	ReasoningTokens int64
	// Cost is in the stored unit of LLMChatRecord.Cost: the currency's
	// amount times 10000.
	Cost float64
}

// sessionTreeSQL is the sessions under each root (root_id), the root itself
// included, at any depth. It never leaves the root's App and user, and ends
// on a loop: UNION drops rows already seen. 'session' is WorkUnitSession.
const sessionTreeSQL = `WITH RECURSIVE tree(root_id, id, app_id, user_id, external_key) AS (
	SELECT id, id, app_id, user_id, external_key FROM work_units WHERE id IN ? AND type = 'session'
	UNION
	SELECT t.root_id, w.id, w.app_id, w.user_id, w.external_key
	FROM work_units w JOIN tree t ON w.parent_id = t.id
	WHERE w.type = 'session' AND w.app_id = t.app_id AND w.user_id = t.user_id
)`

// SessionUsages returns the usage of the sessions with these work unit ids,
// one row per session and currency; a session with no calls has none. A
// session's total always includes its child sessions, at any depth, so every
// per-session total must come from here: a sum over llm_chat_records by
// session_id misses them. A child listed next to its parent counts in both.
//
// It does not check who asks: the caller passes only sessions the user may
// see.
func SessionUsages(db *gorm.DB, workUnitIDs []uint) ([]SessionUsage, error) {
	out := []SessionUsage{}
	if len(workUnitIDs) == 0 {
		return out, nil
	}
	// session_id <> '' lets Postgres use the partial index on session_id.
	err := db.Raw(sessionTreeSQL+`
		SELECT t.root_id AS work_unit_id, r.currency AS currency, COUNT(*) AS calls,
			COALESCE(SUM(r.prompt_tokens), 0) AS prompt_tokens,
			COALESCE(SUM(r.response_tokens), 0) AS response_tokens,
			COALESCE(SUM(r.cache_write_prompt_tokens), 0) AS cache_write_tokens,
			COALESCE(SUM(r.cache_read_prompt_tokens), 0) AS cache_read_tokens,
			COALESCE(SUM(r.total_tokens), 0) AS total_tokens,
			COALESCE(SUM(r.reasoning_tokens), 0) AS reasoning_tokens,
			COALESCE(SUM(r.cost), 0) AS cost
		FROM tree t JOIN llm_chat_records r ON r.session_id = t.external_key AND r.session_id <> ''
			AND r.app_id = t.app_id AND COALESCE(r.identity_user_id, 0) = t.user_id
		WHERE r.deleted_at IS NULL
		GROUP BY t.root_id, r.currency
		ORDER BY t.root_id, r.currency`, workUnitIDs).Scan(&out).Error
	return out, err
}
