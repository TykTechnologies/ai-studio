package models

import (
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// SessionUsage is the usage of one session in one currency, its sub-agents'
// own sessions included.
type SessionUsage struct {
	WorkUnitID       uint
	Currency         string // USD for a record without one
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

// sessionCallOnSQL joins the calls (r) of a session (t): a session id counts
// only within its App and user. Its test for an empty id lets Postgres use the
// partial index on session_id.
var (
	sessionCallOnSQL = `r.session_id = t.external_key AND r.session_id <> ''
			AND r.app_id = t.app_id AND COALESCE(r.identity_user_id, 0) = t.user_id`
	sessionCallWhereSQL = `r.deleted_at IS NULL AND ` + NotOwnCallSQL("r.")
	sessionTreeCallsSQL = `FROM tree t JOIN llm_chat_records r ON ` + sessionCallOnSQL + `
		WHERE ` + sessionCallWhereSQL
)

// sessionUsageSQL are the columns of a SessionUsage over calls (r). The first
// one, the currency, is what to group by.
const sessionUsageSQL = `COALESCE(NULLIF(r.currency, ''), 'USD') AS currency, COUNT(*) AS calls,
			COALESCE(SUM(r.prompt_tokens), 0) AS prompt_tokens,
			COALESCE(SUM(r.response_tokens), 0) AS response_tokens,
			COALESCE(SUM(r.cache_write_prompt_tokens), 0) AS cache_write_tokens,
			COALESCE(SUM(r.cache_read_prompt_tokens), 0) AS cache_read_tokens,
			COALESCE(SUM(r.total_tokens), 0) AS total_tokens,
			COALESCE(SUM(r.reasoning_tokens), 0) AS reasoning_tokens,
			COALESCE(SUM(r.cost), 0) AS cost`

// SessionUsages returns the usage of the sessions with these work unit ids,
// one row per session and currency; a session with no calls has none. A
// session's total always includes its child sessions, at any depth, so every
// per-session total must come from here: a sum over llm_chat_records by
// session_id misses them. A child listed next to its parent counts in both.
//
// It does not check who asks: the caller passes only sessions the user may
// see. The gateway's own calls are left out: they are not the agent's.
func SessionUsages(db *gorm.DB, workUnitIDs []uint) ([]SessionUsage, error) {
	out := []SessionUsage{}
	if len(workUnitIDs) == 0 {
		return out, nil
	}
	err := db.Raw(sessionTreeSQL+`
		SELECT `+sessionUsageSQL+`, t.root_id AS work_unit_id
		`+sessionTreeCallsSQL+`
		GROUP BY 1, t.root_id
		ORDER BY t.root_id, 1`, workUnitIDs).Scan(&out).Error
	return out, err
}

// SessionsStartedAt is when the first of the sessions with these work unit ids
// started, their child sessions included, at any depth: the calls that
// SessionUsages adds up are not older. A child can be older than its parent, when
// it named the parent late.
func SessionsStartedAt(db *gorm.DB, workUnitIDs []uint) (time.Time, error) {
	var first []WorkUnit
	started := "w.started_at"
	if db.Dialector.Name() != "postgres" {
		started = sqliteUTC(started)
	}
	err := db.Raw(sessionTreeSQL+` SELECT w.started_at FROM work_units w WHERE w.id IN (SELECT id FROM tree) ORDER BY `+started+` LIMIT 1`, workUnitIDs).Scan(&first).Error
	if err != nil || len(first) == 0 {
		return time.Time{}, err
	}
	return first[0].StartedAt, nil
}

// SessionTurns returns how many user prompts the calls of the sessions with
// these work unit ids name, their sub-agents' own sessions not included. A
// session is left out when its harness names no turns.
func SessionTurns(db *gorm.DB, workUnitIDs []uint) (map[uint]int64, error) {
	out := map[uint]int64{}
	if len(workUnitIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		ID    uint
		Turns int64
	}
	err := db.Raw(`SELECT t.id AS id, COUNT(DISTINCT r.turn_id) AS turns
		FROM work_units t JOIN llm_chat_records r ON `+sessionCallOnSQL+`
		WHERE t.id IN ? AND t.type = 'session' AND r.turn_id <> '' AND `+sessionCallWhereSQL+`
		GROUP BY t.id`, workUnitIDs).Scan(&rows).Error
	for _, r := range rows {
		out[r.ID] = r.Turns
	}
	return out, err
}

// SessionCall is one call of a session: what was recorded about it, never its
// content.
type SessionCall struct {
	ID uint
	// WorkUnitID is the session that made the call: the one asked for, or a
	// sub-agent's own.
	WorkUnitID            uint
	TimeStamp             time.Time
	LLMID                 uint
	Name                  string // the model
	Vendor                string
	PromptTokens          int
	ResponseTokens        int
	CacheReadPromptTokens int
	// CacheWritePromptTokens and the other counts are as in LLMChatRecord.
	CacheWritePromptTokens int
	TotalTokens            int
	ReasoningTokens        *int
	ToolCalls              int
	Cost                   float64 // in the stored unit, see SessionUsage
	Currency               string
	TotalTimeMS            int
	TurnID                 string
	RequestClass           RequestClass
	AgentTypeID            string
	AgentTypeVersion       string
	AgentTypeSource        string
	AgentVersionFlag       AgentVersionFlag
	AgentTypeMismatch      AgentTypeMismatch
	RequestID              string
}

// SessionCalls returns a page of the calls of one session, its sub-agents'
// own sessions included, oldest first, and how many there are: the calls
// SessionUsages adds up. It does not check who asks either.
func SessionCalls(db *gorm.DB, workUnitID uint, offset, limit int) (calls []SessionCall, total int64, err error) {
	ids := []uint{workUnitID}
	calls = []SessionCall{}
	err = db.Raw(sessionTreeSQL+` SELECT COUNT(*) `+sessionTreeCallsSQL, ids).Scan(&total).Error
	if err != nil || total == 0 {
		return calls, 0, err
	}
	// Older rows have NULL in the columns added later.
	err = db.Raw(sessionTreeSQL+`
		SELECT r.id, t.id AS work_unit_id, r.time_stamp, r.llm_id, r.name, r.vendor, r.prompt_tokens, r.response_tokens,
			COALESCE(r.cache_read_prompt_tokens, 0) AS cache_read_prompt_tokens,
			COALESCE(r.cache_write_prompt_tokens, 0) AS cache_write_prompt_tokens,
			r.total_tokens, r.reasoning_tokens, r.tool_calls, r.cost, COALESCE(NULLIF(r.currency, ''), 'USD') AS currency, r.total_time_ms,
			COALESCE(r.turn_id, '') AS turn_id, COALESCE(r.request_class, '') AS request_class,
			COALESCE(r.agent_type_id, '') AS agent_type_id, COALESCE(r.agent_type_version, '') AS agent_type_version,
			COALESCE(r.agent_type_source, '') AS agent_type_source, COALESCE(r.agent_version_flag, '') AS agent_version_flag,
			COALESCE(r.agent_type_mismatch, '') AS agent_type_mismatch,
			COALESCE(r.request_id, '') AS request_id
		`+sessionTreeCallsSQL+`
		ORDER BY r.time_stamp, r.id LIMIT ? OFFSET ?`, ids, limit, offset).Scan(&calls).Error
	return calls, total, err
}

// CallSession returns the session that made a call: the one with this work unit
// id or a sub-agent's own. It is nil for a call that SessionCalls does not list.
func CallSession(db *gorm.DB, workUnitID, callID uint) (*SessionKey, error) {
	var found []SessionKey
	err := db.Raw(sessionTreeSQL+` SELECT t.app_id AS app_id, t.user_id AS user_id, t.external_key AS session_id `+sessionTreeCallsSQL+` AND r.id = ? LIMIT 1`,
		[]uint{workUnitID}, callID).Scan(&found).Error
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return &found[0], nil
}
