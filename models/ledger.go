package models

import (
	"bytes"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// The context ledger (Enterprise, TAS-103 to TAS-106): what the context of
// each coding agent call was made of, by category, without any content. The
// tables are in core so the schema goldens cover them; in Community Edition
// they stay empty.
//
//   - LedgerCall and LedgerBlock are the raw ledger: insert-only, kept for
//     days, on Postgres in daily partitions.
//   - LedgerTurnRollup, LedgerSessionRollup and LedgerDailyRollup are what
//     the UI and the API read. They outlive the raw rows, are recomputed
//     from them as a whole while those exist, and are never added to. The old
//     rows of a rollup are deleted in the transaction that writes the new.
//
// # Coverage
//
// A call without a ledger row is not covered: a call to another API, one that
// refers to context the vendor stores (contextledger.FPVersion), one without a
// session id, or one of an edge that writes no ledger. It counts in Calls and
// not in CoveredCalls, and is never shown as zero tokens or as a first call.
//
// A call with a row is covered only when the calls it builds on are: its
// ParentCallID, back to a first call, and its StaticCallID. One can be missing
// because its batch was lost or its rows were left out (see below). What the
// kept blocks were is then unknown, so the call counts in Calls only, and none
// of its rows count. The next first call of the thread is covered again. As
// rollups are recomputed, so is the call when the missing rows still arrive.
//
// A session is computed from its first 10,000 calls at most, and fewer when they
// have very many blocks. Later calls are not covered and belong to its last turn.
//
// A call the gateway makes for itself (InteractionType.OwnCall) is not one of
// the agent's calls, although a guardrail judge's chat record has the user,
// agent type and session id of the request it judged. It never gets a ledger
// row, and counts neither in Calls nor in CoveredCalls, in any rollup.
//
// The daily rollup counts the calls with a session id or an agent type. Other
// API traffic can have no ledger row, so it is not in the figure either.
//
// A call can arrive when the partition of its day is gone, or was never made
// because the ledger was just turned on. The hub leaves out that call's rows
// and stores the rest of the pulse.
//
// # Counting blocks
//
// A block can have several rows: an edge that restarted, dropped the state of
// a session or is one of two serving it sends the session's next call as a
// first call, with rows for blocks that already have some. Blocks and Bytes
// therefore count, per session (SessionLedgerBlocks):
//
//   - a message block once per chain hash in its thread. The chain hash is the
//     block and everything before it, so the same file read twice counts twice,
//     and the same block sent again by a later call counts once;
//   - a static block once per fingerprint, for all threads together;
//   - output blocks not at all: they count when they come back as input.
//
// The first row of a covered call, by CalledAt and CallID, is the one that
// counts, with its category and in its turn; later rows are carried content.
// Two cases count content again on purpose, because it was sent again behind
// another prefix, where the vendor's cache does not have it: the messages kept
// after a compaction, and history a sub-agent starts with. A new fingerprint
// key does the same to every session that is running.
//
// # When rollups become final
//
// What a call's context was made of is known only while every raw row of its
// session exists, and sessions can last longer than the retention. So before a
// partition is dropped, on day D (UTC), the pre-drop hook of whichever raw
// table comes first does this for every session that has rows in it and no
// RawExpiredOn yet, in one transaction for each:
//
//  1. It computes the session, its turns and its share of its days a last time,
//     from the raw rows of the calls before D only. A session without calls on D
//     whose rollups are up to date is left as it is.
//  2. It sets the session's RawExpiredOn to D.
//
// Only then does the partition go. A session that could not be computed for
// three days keeps the rollups it has, or gets one without a breakdown, and its
// RawExpiredOn without step 1, so that it does not keep the partition. A session
// that has a RawExpiredOn is left alone, so when the drop fails and runs again on
// a later day, the first D stays. From then on the breakdown, CoveredCalls and
// amounts of the session and its turns are final, and so is its share of each
// day. Its calls on D and later, and any that arrive later, count in Calls only,
// in every rollup.
//
// A day of an App and user is the sum of its sessions' shares
// (LedgerSessionDay), so a final session does not keep the others from being
// computed again. The day itself is final once its shares are gone, some days
// after its raw rows (LedgerSettings.SessionDaysFrom). A call of it that arrives
// later changes nothing in it. Other Apps are not affected, also for UserID 0,
// which stands for the unresolved users of every App.
//
// RawExpiredOn is a whole day, and step 1 stops before it, so that the session
// and the day D agree on which calls are covered: also when the retention is
// lowered in the middle of D, after calls that were covered until then.
//
// Hashes are contextledger.Hash (16 bytes, keyed): two are comparable only
// when FPVersion and KeyID agree. Costs are whole nano units (1e-9) of the
// currency, so the parts of a cost add up to it exactly; one unit of
// LLMChatRecord.Cost is 100,000 of them.

// LedgerCall is one model call. Each successful call to a covered API has
// one; a call without a row is not covered (see "Coverage"), which is neither
// zero tokens nor a first call. A batch from an edge is stored once
// (EdgeAnalyticsBatch).
type LedgerCall struct {
	// CallID is a UUIDv7 the gateway makes, and CalledAt when it received the
	// request (UTC), the partition key.
	CallID   []byte    `gorm:"primaryKey"`
	CalledAt time.Time `gorm:"primaryKey;not null;index:idx_ledger_calls_session,priority:4"`
	// RequestID is the gateway's request id, LLMChatRecord.RequestID. With
	// failover several calls share it, so join on LLMID as well.
	RequestID string `gorm:"type:varchar(64);not null;index:idx_ledger_calls_request_id"`
	EdgeID    string `gorm:"type:varchar(255);not null;default:''"` // "" for Studio's embedded gateway
	// EdgeNamespace is whose dictionary the call counts for: the namespace of the
	// credential the edge reported it with (CanonicalNamespace). NULL is not known.
	EdgeNamespace *string `gorm:"type:varchar(255)"`

	// The session, as on LLMChatRecord: the client declares SessionID, so
	// always select by App and resolved user as well (0 = none).
	AppID     uint   `gorm:"not null;index:idx_ledger_calls_session,priority:1"`
	UserID    uint   `gorm:"not null;index:idx_ledger_calls_session,priority:2"`
	SessionID string `gorm:"type:varchar(255);not null;index:idx_ledger_calls_session,priority:3"` // never ""
	// ThreadID is the sub-agent the call belongs to, "" for the main thread.
	ThreadID string `gorm:"type:varchar(255);not null;default:''"`
	TurnID   string `gorm:"type:varchar(255);not null;default:''"`

	// Where the call went. Another LLM, vendor or model is another prompt
	// cache, even for an unchanged body.
	LLMID      uint   `gorm:"not null"`
	Vendor     string `gorm:"type:varchar(64);not null"`
	Model      string `gorm:"type:varchar(255);not null"`
	WireFormat string `gorm:"type:varchar(32);not null"` // the format the caller spoke

	FPVersion         int16 `gorm:"not null"`
	KeyID             int32 `gorm:"not null"`
	TaxonomyVersionID uint  `gorm:"not null"`

	// Delta says which blocks of the request have rows. ParentCallID is the
	// call it continues and KeptBlocks how many of its first message blocks
	// are the parent's (0 and NULL for a first call). StaticCallID is the call
	// whose rows hold the static blocks: this one when they are new or their
	// set changed. A client_meta block that is new or changed has its row on
	// this call in any case.
	Delta         contextledger.Delta `gorm:"type:smallint;not null"`
	ParentCallID  []byte
	KeptBlocks    int    `gorm:"type:integer;not null"`
	StaticCallID  []byte `gorm:"not null"`
	StaticBlocks  int    `gorm:"type:integer;not null"`
	MessageBlocks int    `gorm:"type:integer;not null"`

	// Evidence for prompt cache misses, never used for deltas. All of it
	// describes the request as sent to the vendor, except the values ending
	// in Received. StaticDigestReceived, ChainHashReceived and
	// SettingsDigestReceived are NULL when the gateway did not change that
	// part. PromptCacheKey and PromptCacheKeyReceived are both always stored:
	// there, NULL means the request had no key.
	StaticSet              []byte `gorm:"not null"`
	StaticDigest           []byte `gorm:"not null"`
	StaticDigestReceived   []byte
	ChainHash              []byte `gorm:"not null"`
	ChainHashReceived      []byte
	SettingsDigest         []byte `gorm:"not null"`
	SettingsDigestReceived []byte
	PromptCacheKey         []byte
	PromptCacheKeyReceived []byte
	CacheMarkers           []contextledger.CacheMarker `gorm:"type:text;serializer:json"` // at most MaxCacheMarkers

	// The vendor's totals. The input is the sum of the first three;
	// CacheWrite1hTokens is a part of CacheWriteTokens and ReasoningTokens of
	// OutputTokens, NULL when the vendor did not say.
	UncachedTokens     int64 `gorm:"not null"`
	CacheReadTokens    int64 `gorm:"not null"`
	CacheWriteTokens   int64 `gorm:"not null"`
	CacheWrite1hTokens int64 `gorm:"column:cache_write_1h_tokens;not null"`
	OutputTokens       int64 `gorm:"not null"`
	ReasoningTokens    *int64
}

// TableName pins the table name.
func (LedgerCall) TableName() string { return "ledger_calls" }

// LedgerBlock is a block of a call that its parent did not have, or a block
// of the response. The tokens of an input block are those it added to the
// call that brought it; later calls carry it without a row. After a first
// call in the middle of a session, a block can have several rows: count with
// SessionLedgerBlocks.
type LedgerBlock struct {
	CallID []byte             `gorm:"primaryKey"`
	Part   contextledger.Part `gorm:"primaryKey;autoIncrement:false;type:smallint"`
	// Ordinal is the block's 0-based position among the call's blocks of its
	// part, the kept ones included.
	Ordinal  int       `gorm:"primaryKey;autoIncrement:false;type:integer"`
	CalledAt time.Time `gorm:"primaryKey;not null"` // the call's

	Kind        contextledger.Kind `gorm:"type:smallint;not null"`
	Role        contextledger.Role `gorm:"type:smallint;not null"`
	Name        string             `gorm:"type:varchar(255);not null;default:''"` // tool name, or the type of an "other" block
	Fingerprint []byte             `gorm:"not null"`
	// ChainHash is the chain hash of the call's messages up to and including
	// this one. NULL unless Part is PartInput.
	ChainHash []byte
	// ToolRef links a tool result to its call (contextledger.Key.ToolRef).
	ToolRef []byte
	Bytes   int `gorm:"type:integer;not null"`
	Tokens  int `gorm:"type:integer;not null"`
	// Apportioned: the tokens are a share of a total, not exact.
	Apportioned bool `gorm:"not null"`

	CategoryID contextledger.CategoryID `gorm:"type:smallint;not null"`
	Source     contextledger.Source     `gorm:"type:smallint;not null"`
	// ClassifierLLMID and Confidence are set when a model classified it.
	ClassifierLLMID *uint
	Confidence      *float32 `gorm:"type:real"`
}

// TableName pins the table name.
func (LedgerBlock) TableName() string { return "ledger_blocks" }

// SessionLedgerBlocks returns the rows of a session's blocks that count in
// Blocks and Bytes, sub-agents included, in the order they were sent: one per
// message block and thread, and one per static block, of covered calls.
func SessionLedgerBlocks(db *gorm.DB, appID, userID uint, sessionID string) ([]LedgerBlock, error) {
	var calls []LedgerCall
	err := db.Select("call_id", "called_at", "thread_id", "fp_version", "key_id", "parent_call_id", "static_call_id").
		Where("app_id = ? AND user_id = ? AND session_id = ?", appID, userID, sessionID).Find(&calls).Error
	if err != nil {
		return nil, err
	}
	var rows []LedgerBlock
	err = db.Raw(`SELECT b.* FROM ledger_calls c JOIN ledger_blocks b ON b.call_id = c.call_id AND b.called_at = c.called_at
		WHERE c.app_id = ? AND c.user_id = ? AND c.session_id = ? AND b.part IN (?, ?)
		ORDER BY b.called_at, b.call_id, b.part, b.ordinal`,
		appID, userID, sessionID, contextledger.PartStatic, contextledger.PartInput).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	counted := CountedLedgerBlocks(CoveredLedgerCalls(calls), rows)
	out := make([]LedgerBlock, len(counted))
	for i, row := range counted {
		out[i] = *row
	}
	return out, nil
}

// CountedLedgerBlocks returns the rows that count in Blocks and Bytes, of a
// session's rows in the order they were sent. covered is CoveredLedgerCalls of
// all its calls.
func CountedLedgerBlocks(covered map[string]*LedgerCall, rows []LedgerBlock) (out []*LedgerBlock) {
	type content struct {
		fpVersion int16
		keyID     int32
		part      contextledger.Part
		thread    string
		hash      string
	}
	seen := map[content]bool{}
	for i := range rows {
		row := &rows[i]
		call := covered[string(row.CallID)]
		if call == nil || row.Part == contextledger.PartOutput || !row.CalledAt.Equal(call.CalledAt) {
			continue
		}
		c := content{call.FPVersion, call.KeyID, row.Part, "", string(row.Fingerprint)}
		if row.Part == contextledger.PartInput {
			c.thread, c.hash = call.ThreadID, string(row.ChainHash)
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, row)
		}
	}
	return out
}

// CoveredLedgerCalls returns, by CallID, the calls of a session that build
// only on calls that are covered too. Of several rows with one CallID the first
// is the call. As a call is covered after the ones it needs, going from parent
// to parent always ends.
func CoveredLedgerCalls(calls []LedgerCall) map[string]*LedgerCall {
	byID := make(map[string]*LedgerCall, len(calls))
	for i := range calls {
		c := &calls[i]
		if len(c.CallID) == 0 { // "" in ParentCallID is no call
			continue
		}
		if have := byID[string(c.CallID)]; have == nil || c.CalledAt.Before(have.CalledAt) {
			byID[string(c.CallID)] = c
		}
	}
	needs, dependents := make(map[*LedgerCall]int, len(byID)), map[string][]*LedgerCall{}
	var next []*LedgerCall
	for _, c := range byID {
		need := func(id []byte) {
			needs[c]++
			dependents[string(id)] = append(dependents[string(id)], c)
		}
		if len(c.ParentCallID) > 0 {
			need(c.ParentCallID)
		}
		if !bytes.Equal(c.StaticCallID, c.CallID) {
			need(c.StaticCallID)
		}
		if needs[c] == 0 {
			next = append(next, c)
		}
	}
	covered := make(map[string]*LedgerCall, len(calls))
	for len(next) > 0 {
		c := next[len(next)-1]
		next = next[:len(next)-1]
		covered[string(c.CallID)] = c
		for _, d := range dependents[string(c.CallID)] {
			if needs[d]--; needs[d] == 0 {
				next = append(next, d)
			}
		}
	}
	return covered
}

// LedgerKey is a fingerprint key of the installation. The one with the
// highest id is in use; a new one makes every session start anew. SecretEncrypted
// is encrypted like other secrets and never returned by an API.
type LedgerKey struct {
	ID              int32     `gorm:"primaryKey;autoIncrement:false"`
	SecretEncrypted string    `json:"-" gorm:"type:text;not null"`
	CreatedAt       time.Time `gorm:"not null"`
}

// TableName pins the table name.
func (LedgerKey) TableName() string { return "ledger_keys" }

// LedgerFingerprint is a static block seen in many sessions of a namespace: a
// system prompt, a tool definition, an instruction file. Blocks of a single
// session, and client metadata, are never in here.
type LedgerFingerprint struct {
	ID          uint               `gorm:"primaryKey"`
	Namespace   string             `gorm:"type:varchar(255);not null;uniqueIndex:idx_ledger_fingerprints_hash,priority:1"` // LedgerCall.EdgeNamespace
	FPVersion   int16              `gorm:"not null;uniqueIndex:idx_ledger_fingerprints_hash,priority:2"`
	KeyID       int32              `gorm:"not null;uniqueIndex:idx_ledger_fingerprints_hash,priority:3"`
	Fingerprint []byte             `gorm:"not null;uniqueIndex:idx_ledger_fingerprints_hash,priority:4"`
	Kind        contextledger.Kind `gorm:"type:smallint;not null"`
	Name        string             `gorm:"type:varchar(255);not null;default:''"`
	Bytes       int                `gorm:"type:integer;not null"`
	Sessions    int64              `gorm:"not null"` // the most sessions it was seen in within 24 hours
	FirstSeenAt time.Time          `gorm:"not null"`
	LastSeenAt  time.Time          `gorm:"not null;index"`
}

// TableName pins the table name.
func (LedgerFingerprint) TableName() string { return "ledger_fingerprints" }

// LedgerFingerprintCategory is a model's category for a dictionary entry in one
// taxonomy version. Edges get those of their own namespace with their
// configuration.
type LedgerFingerprintCategory struct {
	FingerprintID     uint                     `gorm:"primaryKey;autoIncrement:false"`
	TaxonomyVersionID uint                     `gorm:"primaryKey;autoIncrement:false"`
	CategoryID        contextledger.CategoryID `gorm:"type:smallint;not null"`
	Source            contextledger.Source     `gorm:"type:smallint;not null"`
	ClassifierLLMID   *uint
	Confidence        *float32 `gorm:"type:real"`
	UpdatedAt         time.Time
}

// TableName pins the table name.
func (LedgerFingerprintCategory) TableName() string { return "ledger_fingerprint_categories" }

// LedgerUsage is what one category cost in a turn or a session, by tool,
// model and currency. The rows of a rollup add up to its totals.
type LedgerUsage struct {
	CategoryID contextledger.CategoryID `json:"category_id"`
	// Tool is the tool the content belongs to, or the MCP server; "" for none.
	Tool     string `json:"tool,omitempty"`
	LLMID    uint   `json:"llm_id"`
	Model    string `json:"model"`
	Currency string `json:"currency"`
	LedgerAmounts
}

// LedgerAmounts are the measures of a rollup row. Blocks and Bytes are the
// distinct content that came in (see "Counting blocks" above). Tokens and
// costs count every call that sent or produced the content. The carried ones
// are the part of those after the call whose row counts, until the content
// was dropped by a compaction or the session ended. Apportioned tokens are
// estimates.
type LedgerAmounts struct {
	Blocks            int64 `json:"blocks" gorm:"not null;default:0"`
	Bytes             int64 `json:"bytes" gorm:"not null;default:0"`
	UncachedTokens    int64 `json:"uncached_tokens" gorm:"not null;default:0"`
	CacheReadTokens   int64 `json:"cache_read_tokens" gorm:"not null;default:0"`
	CacheWriteTokens  int64 `json:"cache_write_tokens" gorm:"not null;default:0"`
	OutputTokens      int64 `json:"output_tokens" gorm:"not null;default:0"`
	CarriedTokens     int64 `json:"carried_tokens" gorm:"not null;default:0"`
	ApportionedTokens int64 `json:"apportioned_tokens" gorm:"not null;default:0"`
	CostNanos         int64 `json:"cost_nanos" gorm:"not null;default:0"`
	CarriedCostNanos  int64 `json:"carried_cost_nanos" gorm:"not null;default:0"`
	// CacheWrite1hTokens is the part of CacheWriteTokens that is kept for an hour.
	// NULL is not known when there are cache writes: the row, or one it is the sum
	// of, was written by a version before schema 98. A session's and a turn's own
	// column is always NULL, their Usage has it: an older replica that writes a
	// session again would leave the column as it is.
	CacheWrite1hTokens *int64 `json:"cache_write_1h_tokens,omitempty" gorm:"column:cache_write_1h_tokens"`
}

// LedgerTotals are the totals of a turn or a session.
type LedgerTotals struct {
	// Calls and CoveredCalls are as under "Coverage" above: judge calls are in
	// neither. The breakdown is of the covered ones only.
	Calls        int64 `gorm:"not null;default:0"`
	CoveredCalls int64 `gorm:"not null;default:0"`
	LedgerAmounts
	ReasoningTokens int64 `gorm:"not null;default:0"`
	// Currency is "" when the calls were priced in several; the costs above are
	// then 0 and those of Usage, each in its own currency, are the only ones.
	Currency string `gorm:"type:varchar(8);not null;default:''"`
	// Usage is the breakdown.
	Usage []LedgerUsage `gorm:"type:text;serializer:json"`
}

// LedgerTurnRollup is one turn of a session. TurnID is the harness's id of
// the user prompt, or one the roller makes when it names none. A call that
// names no turn belongs to the one before it, and those before the first turn
// belong to that one. The rollup is final when its session is
// (LedgerSessionRollup.RawExpiredOn).
type LedgerTurnRollup struct {
	ID        uint      `gorm:"primaryKey"`
	AppID     uint      `gorm:"not null;uniqueIndex:idx_ledger_turn_rollups_turn,priority:1"`
	UserID    uint      `gorm:"not null;uniqueIndex:idx_ledger_turn_rollups_turn,priority:2"`
	SessionID string    `gorm:"type:varchar(255);not null;uniqueIndex:idx_ledger_turn_rollups_turn,priority:3"`
	TurnID    string    `gorm:"type:varchar(255);not null;uniqueIndex:idx_ledger_turn_rollups_turn,priority:4"`
	StartedAt time.Time `gorm:"not null;index"`
	EndedAt   time.Time `gorm:"not null"`
	LedgerTotals
	// TaxonomyVersionID is that of the last covered call, 0 for none. Earlier
	// calls can have been classified by another version; a category id means
	// the same in all.
	TaxonomyVersionID uint `gorm:"not null"`
	UpdatedAt         time.Time
}

// TableName pins the table name.
func (LedgerTurnRollup) TableName() string { return "ledger_turn_rollups" }

// LedgerSessionRollup is one session, sub-agents included. Recomputing it
// keeps its ID, which insights and what-if results refer to.
type LedgerSessionRollup struct {
	ID        uint   `gorm:"primaryKey"`
	AppID     uint   `gorm:"not null;uniqueIndex:idx_ledger_session_rollups_session,priority:1"`
	UserID    uint   `gorm:"not null;uniqueIndex:idx_ledger_session_rollups_session,priority:2;index:idx_ledger_session_rollups_user,priority:1"`
	SessionID string `gorm:"type:varchar(255);not null;uniqueIndex:idx_ledger_session_rollups_session,priority:3"`
	// WorkUnitID is the session's WorkUnit.
	WorkUnitID *uint `gorm:"index"`
	// AgentType is a CatalogAgentType.ID, "" when unknown.
	AgentType string    `gorm:"type:varchar(64);not null;default:'';index:idx_ledger_session_rollups_agent_type,priority:1"`
	ProjectID *uint     `gorm:"index:idx_ledger_session_rollups_project,priority:1"`
	TeamID    *uint     `gorm:"index:idx_ledger_session_rollups_team,priority:1"`
	StartedAt time.Time `gorm:"not null;index:idx_ledger_session_rollups_started;index:idx_ledger_session_rollups_user,priority:2;index:idx_ledger_session_rollups_agent_type,priority:2;index:idx_ledger_session_rollups_project,priority:2;index:idx_ledger_session_rollups_team,priority:2"`
	EndedAt   time.Time `gorm:"not null"`
	Turns     int64     `gorm:"not null;default:0"`
	// RawExpiredOn is the UTC day on which the first of the session's raw rows
	// were dropped, NULL while all exist. It is never cleared, and the
	// breakdown is final once it is set.
	RawExpiredOn *time.Time `gorm:"type:date"`
	LedgerTotals
	TaxonomyVersionID uint `gorm:"not null"` // as in LedgerTurnRollup
	UpdatedAt         time.Time
}

// TableName pins the table name.
func (LedgerSessionRollup) TableName() string { return "ledger_session_rollups" }

// LedgerDailyRollup is the usage of a category by one user of an App on a UTC
// day. A day is recomputed as a whole for an App and user, and its old rows
// deleted, until it is final (see above).
//
// Tool names come from the clients. A day has rows for the LedgerToolLimit that
// cost most; the others are added up as LedgerOtherTools. So has the usage of a
// session or a turn.
//
// The rows with contextledger.CategoryNone hold the calls: Calls and
// CoveredCalls, with no tool and no amounts. In all other rows those two are 0,
// so sums over any rows are right.
type LedgerDailyRollup struct {
	Day        time.Time                `gorm:"primaryKey;type:date"`
	UserID     uint                     `gorm:"primaryKey;autoIncrement:false"`
	AppID      uint                     `gorm:"primaryKey;autoIncrement:false"`
	ProjectID  uint                     `gorm:"primaryKey;autoIncrement:false"` // 0 = none
	TeamID     uint                     `gorm:"primaryKey;autoIncrement:false"` // 0 = none
	AgentType  string                   `gorm:"primaryKey;type:varchar(64)"`
	LLMID      uint                     `gorm:"primaryKey;autoIncrement:false"`
	Model      string                   `gorm:"primaryKey;type:varchar(255)"`
	CategoryID contextledger.CategoryID `gorm:"primaryKey;autoIncrement:false;type:smallint"`
	Tool       string                   `gorm:"primaryKey;type:varchar(255)"` // as in LedgerUsage
	Currency   string                   `gorm:"primaryKey;type:varchar(8)"`
	// Calls and CoveredCalls are as in LedgerTotals.
	Calls        int64 `gorm:"not null;default:0"`
	CoveredCalls int64 `gorm:"not null;default:0"`
	LedgerAmounts
	UpdatedAt time.Time
}

// TableName pins the table name.
func (LedgerDailyRollup) TableName() string { return "ledger_daily_rollups" }

// LedgerSessionDay is a session's share of a daily rollup, or, with SessionID
// "", that of the App and user's calls without a session. A day is the sum of
// its shares, so a session can be computed without the others of its days. It
// is internal: no API reads it. Shares go some days after the raw rows, and from
// then on their days are never written again (LedgerSettings.SessionDaysFrom).
type LedgerSessionDay struct {
	AppID      uint                     `gorm:"primaryKey;autoIncrement:false"`
	UserID     uint                     `gorm:"primaryKey;autoIncrement:false"`
	Day        time.Time                `gorm:"primaryKey;type:date;index:idx_ledger_session_days_day"`
	SessionID  string                   `gorm:"primaryKey;type:varchar(255)"`
	ProjectID  uint                     `gorm:"primaryKey;autoIncrement:false"`
	TeamID     uint                     `gorm:"primaryKey;autoIncrement:false"`
	AgentType  string                   `gorm:"primaryKey;type:varchar(64)"`
	LLMID      uint                     `gorm:"primaryKey;autoIncrement:false"`
	Model      string                   `gorm:"primaryKey;type:varchar(255)"`
	CategoryID contextledger.CategoryID `gorm:"primaryKey;autoIncrement:false;type:smallint"`
	Tool       string                   `gorm:"primaryKey;type:varchar(255)"`
	Currency   string                   `gorm:"primaryKey;type:varchar(8)"`

	Calls        int64 `gorm:"not null;default:0"`
	CoveredCalls int64 `gorm:"not null;default:0"`
	LedgerAmounts
}

// TableName pins the table name.
func (LedgerSessionDay) TableName() string { return "ledger_session_days" }

// LedgerSettings are the ledger's settings, one row with id 1; without it
// the ledger is off.
type LedgerSettings struct {
	ID            uint `gorm:"primaryKey;autoIncrement:false"`
	Enabled       bool `gorm:"not null"`
	RetentionDays int  `gorm:"not null;default:7"` // of the raw ledger, 1 to 30
	// TaxonomyVersionID is the published version edges classify by; 0 is the
	// starter taxonomy's current one.
	TaxonomyVersionID uint `gorm:"not null;default:0"`
	// ClassifierLLMID is the decision model for blocks the rules cannot
	// place; NULL for none. ClassifierSample is the share of them it is
	// asked about, 0 to 1.
	ClassifierLLMID  *uint
	ClassifierSample float64 `gorm:"not null"`
	// SessionDaysFrom is the first day LedgerSessionDay still has all rows of.
	// Daily rollups before it are never written again. NULL until some went.
	SessionDaysFrom *time.Time `gorm:"type:date"`
	// Archive is a LedgerArchive as JSON, "" for none.
	Archive string `gorm:"type:text;not null;default:''"`
	// RequireApprovedFiles raises an integrity alert for every instruction file
	// that nobody approved (StoreInstructionFiles).
	RequireApprovedFiles bool `gorm:"not null;default:false"`
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

// TableName pins the table name.
func (LedgerSettings) TableName() string { return "ledger_settings" }

// LedgerCategory reserves a category id. A row is never deleted or renumbered:
// the ledger and its rollups refer to it.
type LedgerCategory struct {
	ID        contextledger.CategoryID `gorm:"primaryKey;autoIncrement:false;type:smallint"`
	Key       string                   `gorm:"type:varchar(128);not null;uniqueIndex"`
	CreatedAt time.Time
}

// TableName pins the table name.
func (LedgerCategory) TableName() string { return "ledger_categories" }

// Taxonomy is a named set of categories, published as versions.
type Taxonomy struct {
	ID          uint   `gorm:"primaryKey"`
	Slug        string `gorm:"type:varchar(128);not null;uniqueIndex"`
	Name        string `gorm:"type:varchar(255);not null"`
	Description string `gorm:"type:text;not null;default:''"`
	Builtin     bool   `gorm:"not null"` // Studio's; it can be forked, not edited
	// ForkedFromVersionID is the version a fork started from.
	ForkedFromVersionID *uint
	// CurrentVersionID is the published version in use, NULL before the first.
	CurrentVersionID *uint
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// TableName pins the table name.
func (Taxonomy) TableName() string { return "taxonomies" }

// TaxonomyVersion is a version of a taxonomy: a draft until PublishedAt is
// set, and never changed after that.
type TaxonomyVersion struct {
	ID          uint `gorm:"primaryKey"`
	TaxonomyID  uint `gorm:"not null;uniqueIndex:idx_taxonomy_versions_version,priority:1"`
	Version     int  `gorm:"not null;uniqueIndex:idx_taxonomy_versions_version,priority:2"`
	PublishedAt *time.Time
	PublishedBy *uint // User.ID, NULL for Studio
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// TableName pins the table name.
func (TaxonomyVersion) TableName() string { return "taxonomy_versions" }

// TaxonomyCategory is a category as a taxonomy version describes it. The
// description is also what the classifier model is told.
type TaxonomyCategory struct {
	TaxonomyVersionID uint                      `gorm:"primaryKey;autoIncrement:false"`
	CategoryID        contextledger.CategoryID  `gorm:"primaryKey;autoIncrement:false;type:smallint"`
	ParentID          *contextledger.CategoryID `gorm:"type:smallint"`
	Name              string                    `gorm:"type:varchar(255);not null"`
	Description       string                    `gorm:"type:text;not null;default:''"`
	Position          int                       `gorm:"not null"`
}

// TableName pins the table name.
func (TaxonomyCategory) TableName() string { return "taxonomy_categories" }

// LedgerInsightScope is what an insight is about.
type LedgerInsightScope string

const (
	LedgerInsightSession   LedgerInsightScope = "session"    // ScopeID is LedgerSessionRollup.ID
	LedgerInsightProject   LedgerInsightScope = "project"    // Project.ID
	LedgerInsightAgentType LedgerInsightScope = "agent_type" // CatalogAgentType.ID
)

// LedgerInsight is a finding of a deterministic rule. The same input gives
// the same DedupeKey, so running a rule again updates its row.
type LedgerInsight struct {
	ID          uint               `gorm:"primaryKey"`
	Rule        string             `gorm:"type:varchar(64);not null;uniqueIndex:idx_ledger_insights_finding,priority:1"`
	RuleVersion int                `gorm:"not null;uniqueIndex:idx_ledger_insights_finding,priority:2"`
	ScopeType   LedgerInsightScope `gorm:"type:varchar(16);not null;uniqueIndex:idx_ledger_insights_finding,priority:3"`
	ScopeID     string             `gorm:"type:varchar(64);not null;uniqueIndex:idx_ledger_insights_finding,priority:4"`
	DedupeKey   string             `gorm:"type:varchar(64);not null;uniqueIndex:idx_ledger_insights_finding,priority:5"`
	// For filters, copied from the scope.
	AppID     *uint
	UserID    *uint  `gorm:"index:idx_ledger_insights_user,priority:1"`
	ProjectID *uint  `gorm:"index:idx_ledger_insights_project,priority:1"`
	AgentType string `gorm:"type:varchar(64);not null;default:''"`
	// EvidenceCallIDs are LLMChatRecord.ID values, a bounded number; Details are
	// the rule's figures, "calls" among them, which counts all of the calls.
	// Neither holds content.
	EvidenceCallIDs []string       `gorm:"type:text;serializer:json"`
	Details         map[string]any `gorm:"type:text;serializer:json"`
	WastedTokens    int64          `gorm:"not null;default:0"` // estimates
	WastedCostNanos int64          `gorm:"not null;default:0"`
	Currency        string         `gorm:"type:varchar(8);not null;default:''"`
	FirstCallAt     time.Time      `gorm:"not null"`
	LastCallAt      time.Time      `gorm:"not null;index;index:idx_ledger_insights_user,priority:2;index:idx_ledger_insights_project,priority:2"`
	DismissedAt     *time.Time
	DismissedBy     *uint
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// TableName pins the table name.
func (LedgerInsight) TableName() string { return "ledger_insights" }

// WhatIfScope is what a what-if run recalculates: named sessions, or all calls of
// a period that match the other members.
type WhatIfScope struct {
	SessionRollupIDs []uint     `json:"session_rollup_ids,omitempty"`
	ProjectID        *uint      `json:"project_id,omitempty"`
	AgentType        string     `json:"agent_type,omitempty"`
	From             *time.Time `json:"from,omitempty"` // UTC days
	To               *time.Time `json:"to,omitempty"`   // exclusive
}

// WhatIfReason is why a lever was not applied, or why calls are not in a figure.
type WhatIfReason string

const (
	WhatIfNotAvailable  WhatIfReason = "not_available"     // this version cannot calculate it
	WhatIfNeedsSessions WhatIfReason = "needs_sessions"    // not for a period
	WhatIfNeedsPeriod   WhatIfReason = "needs_period"      // not for sessions
	WhatIfNoCalls       WhatIfReason = "no_calls"          // no covered call to calculate with
	WhatIfModelNotUsed  WhatIfReason = "model_not_used"    // no covered call of the model to replace
	WhatIfNoMCPTools    WhatIfReason = "no_mcp_tools"      // no MCP tools were defined in the calls
	WhatIfCacheSplit    WhatIfReason = "cache_split"       // rollups of an older version do not say how much was written to the cache for an hour
	WhatIfNoPrice       WhatIfReason = "no_price"          // the model has no list price, or not all that is needed
	WhatIfNoLifetime    WhatIfReason = "no_cache_lifetime" // no call wrote to a cache whose lifetime can be chosen
	WhatIfRawExpired    WhatIfReason = "raw_expired"       // raw rows are gone
	WhatIfTooManyTools  WhatIfReason = "too_many_tools"    // LedgerOtherTools hides which were called
	WhatIfSessionGone   WhatIfReason = "session_gone"
	WhatIfCurrency      WhatIfReason = "currency"   // priced in another one than the run, or in several
	WhatIfRowLimit      WhatIfReason = "row_limit"  // more calls than one run looks at
	WhatIfTimeLimit     WhatIfReason = "time_limit" // it took too long to look at all calls
)

// Why a rule cannot be decided for a tool call. With the first five, the hook on
// the developer's machine knows what is missing here.
const (
	WhatIfInputNotCaptured WhatIfReason = "input_not_captured"
	WhatIfInputTruncated   WhatIfReason = "input_truncated"
	WhatIfInputRedacted    WhatIfReason = "input_redacted"
	WhatIfPlaceUnknown     WhatIfReason = "place_unknown"  // it depends on the working or home folder, or the system
	WhatIfCallsInside      WhatIfReason = "calls_inside"   // it runs code that can call other tools
	WhatIfHookUndecided    WhatIfReason = "hook_undecided" // the hook cannot decide it either
	WhatIfNoHook           WhatIfReason = "no_hook"        // no hook sees the call
	WhatIfAgentUnknown     WhatIfReason = "agent_unknown"  // the call does not say which agent it is from
)

// WhatIfLever is a lever of a run and what it comes to. Each is calculated on
// its own, so the savings of two do not add up.
type WhatIfLever struct {
	ID     string         `json:"id"`
	Params map[string]any `json:"params,omitempty"`
	// Level is the data it was calculated from, or would need.
	Level contextledger.Level `json:"level"`
	// Skipped is why it was not applied, "" when it was. It has no figures then,
	// which is not the same as no savings.
	Skipped WhatIfReason `json:"skipped,omitempty"`
	// QualityUnknown says that the answers would be another model's, and nothing
	// here tells whether they would do.
	QualityUnknown bool `json:"quality_unknown,omitempty"`
	// Baseline is what Projected compares with. It can have fewer calls than the
	// run's.
	Baseline  *WhatIfTotals `json:"baseline,omitempty"`
	Projected *WhatIfTotals `json:"projected,omitempty"`
	// Items are the tools or servers that would save most, or the days on which a
	// budget was reached, and ItemCount how many there are in all.
	Items     []WhatIfItem `json:"items,omitempty"`
	ItemCount int          `json:"item_count,omitempty"`
	// Matches is the result of a tool rule, which has no figures. nil when it was
	// skipped.
	Matches *WhatIfMatches `json:"matches,omitempty"`
}

// WhatIfMatches are the recorded tool calls that a rule is about. It has ids and
// tool names, and nothing of what a call said.
type WhatIfMatches struct {
	// Calls are the model calls of the scope, and CheckedCalls those whose tool
	// calls are known. What the others asked for is in no other number here.
	Calls        int64 `json:"calls"`
	CheckedCalls int64 `json:"checked_calls"`
	// ToolCalls are the tool calls of the rule's kind in the checked ones: it matches
	// Matched of them, and cannot be decided for NotEvaluable.
	ToolCalls    int64 `json:"tool_calls"`
	Matched      int64 `json:"matched"`
	NotEvaluable int64 `json:"not_evaluable"`
	// Reasons say why, for each of the NotEvaluable, most frequent first.
	Reasons []WhatIfUnclear `json:"reasons,omitempty"`
	// Incomplete is why calls that were recorded in detail once were not checked.
	Incomplete []WhatIfReason `json:"incomplete,omitempty"`
	// Sessions are those with most matches, and SessionCount how many there are.
	Sessions     []WhatIfMatchedSession `json:"sessions,omitempty"`
	SessionCount int                    `json:"session_count"`
}

// WhatIfUnclear are tool calls that a rule cannot be decided for.
type WhatIfUnclear struct {
	Reason WhatIfReason `json:"reason"`
	Calls  int64        `json:"calls"`
}

// WhatIfMatchedSession is a session with tool calls that a rule matches or cannot
// be decided for.
type WhatIfMatchedSession struct {
	SessionRollupID uint  `json:"session_rollup_id,omitempty"` // 0 when it has no rollup
	Matched         int64 `json:"matched"`
	NotEvaluable    int64 `json:"not_evaluable"`
	// Calls are the last of them, newest first.
	Calls []WhatIfMatchedCall `json:"calls"`
}

// WhatIfMatchedCall is one tool call.
type WhatIfMatchedCall struct {
	RecordID     uint      `json:"record_id"` // LLMChatRecord.ID of the model call that asked for it
	At           time.Time `json:"at"`
	Tool         string    `json:"tool"` // as the model named it
	NotEvaluable bool      `json:"not_evaluable,omitempty"`
}

// WhatIfItem is what a lever saves on one tool or MCP server, or what was spent
// over a budget from one day on.
type WhatIfItem struct {
	Name      string `json:"name"`
	Blocks    int64  `json:"blocks"` // definitions or results
	Tokens    int64  `json:"tokens"` // in all calls that sent them
	CostNanos int64  `json:"cost_nanos"`
}

// WhatIfTotals are the baseline or the projection of a run. All but Calls is of
// the covered calls only (see "Coverage").
type WhatIfTotals struct {
	Calls            int64  `json:"calls"`
	CoveredCalls     int64  `json:"covered_calls"`
	FailedCalls      int64  `json:"failed_calls,omitempty"` // counted unchanged, as a lever failed on them
	UncachedTokens   int64  `json:"uncached_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	CostNanos        int64  `json:"cost_nanos"`
	Tokenizer        string `json:"tokenizer,omitempty"`
	// LeftOut is the part of the scope that is in none of the figures above.
	LeftOut []WhatIfLeftOut `json:"left_out,omitempty"`
}

// WhatIfLeftOut are calls that are not in a figure: those of a session, or of a
// period when SessionRollupID is 0.
type WhatIfLeftOut struct {
	SessionRollupID uint         `json:"session_rollup_id,omitempty"`
	Calls           int64        `json:"calls"`
	Reason          WhatIfReason `json:"reason"`
}

// WhatIfStatus is the state of a run.
type WhatIfStatus string

const (
	WhatIfRunning WhatIfStatus = "running"
	WhatIfDone    WhatIfStatus = "done"
	WhatIfFailed  WhatIfStatus = "failed"
)

// WhatIfResult is a saved what-if run. Its figures are estimates.
type WhatIfResult struct {
	ID         uint          `gorm:"primaryKey"`
	Name       string        `gorm:"type:varchar(255);not null"`
	CreatedBy  uint          `gorm:"not null;index"` // User.ID
	Shared     bool          `gorm:"not null"`       // visible to others who may see its scope
	ProjectID  *uint         `gorm:"index"`          // the scope's, for access checks
	Status     WhatIfStatus  `gorm:"type:varchar(16);not null;default:'running'"`
	Error      string        `gorm:"type:text;not null;default:''"` // of a failed run, for its user
	FinishedAt *time.Time    // nil while it runs
	Scope      WhatIfScope   `gorm:"type:text;not null;serializer:json"`
	Levers     []WhatIfLever `gorm:"type:text;not null;serializer:json"`
	Baseline   WhatIfTotals  `gorm:"type:text;not null;serializer:json"`
	Currency   string        `gorm:"type:varchar(8);not null;default:''"`
	// Prices are the list prices that recorded costs were divided by.
	Prices    []ModelPrice `gorm:"type:text;not null;serializer:json"`
	CreatedAt time.Time    `gorm:"index"`
}

// TableName pins the table name.
func (WhatIfResult) TableName() string { return "whatif_results" }

// ledgerRawModels are the raw ledger's tables, partitioned on Postgres.
func ledgerRawModels() []any { return []any{&LedgerCall{}, &LedgerBlock{}} }

// ledgerModels are the ledger's other tables.
func ledgerModels() []any {
	return []any{
		&LedgerKey{}, &LedgerFingerprint{}, &LedgerFingerprintCategory{},
		&LedgerTurnRollup{}, &LedgerSessionRollup{}, &LedgerDailyRollup{},
		&LedgerRollRequest{}, &LedgerSessionDay{},
		&LedgerSettings{}, &LedgerCategory{}, &Taxonomy{}, &TaxonomyVersion{}, &TaxonomyCategory{},
		&LedgerInsight{}, &WhatIfResult{},
	}
}

// migrateLedger creates the context ledger's tables. On Postgres the raw
// ones are partitioned by day from the start, as an existing table cannot be
// turned into a partitioned one. They have no partitions yet, so they take no
// rows until pkg/partition maintains them (a table named "ledger_calls" or
// "ledger_blocks", by Day).
func migrateLedger(db *gorm.DB) error {
	// The dictionary was one for all namespaces before. It starts empty and is
	// made from calls stored from now on: those before have no namespace.
	if m := db.Migrator(); m.HasTable(&LedgerFingerprint{}) && !m.HasColumn(&LedgerFingerprint{}, "namespace") {
		if err := m.DropTable(&LedgerFingerprintCategory{}, &LedgerFingerprint{}); err != nil {
			return err
		}
	}
	// It was NOT NULL without a default, from schema 84 on. Each lever has its own
	// projection now.
	if db.Migrator().HasColumn(&WhatIfResult{}, "projected") {
		if err := db.Exec("ALTER TABLE whatif_results DROP COLUMN projected").Error; err != nil {
			return err
		}
	}
	if err := db.AutoMigrate(ledgerModels()...); err != nil {
		return err
	}
	raw := db
	if db.Dialector.Name() == "postgres" {
		raw = db.Set("gorm:table_options", "PARTITION BY RANGE (called_at)")
	}
	if err := raw.AutoMigrate(ledgerRawModels()...); err != nil {
		return err
	}
	// By time. Rows arrive in order, so on Postgres a BRIN index does, which
	// is tiny; gorm cannot declare one that SQLite accepts.
	using := ""
	if db.Dialector.Name() == "postgres" {
		using = "USING brin "
	}
	for _, table := range []string{"ledger_calls", "ledger_blocks"} {
		if err := db.Exec("CREATE INDEX IF NOT EXISTS idx_" + table + "_called_at ON " + table + " " + using + "(called_at)").Error; err != nil {
			return err
		}
	}
	return nil
}

// EnsureStarterTaxonomy seeds the starter coding taxonomy, published, and the
// ids of its categories. It runs on every start under the migration lock. Ids
// that are missing are added, but a version is never changed once it exists: a
// later set of starter categories needs a version of its own, and its keys can
// be taken: by a category an administrator added, which keeps key and id.
func EnsureStarterTaxonomy(db *gorm.DB) error {
	now := time.Now().UTC()
	err := db.Transaction(func(tx *gorm.DB) error {
		ids := make([]LedgerCategory, len(contextledger.StarterCategories))
		for i, c := range contextledger.StarterCategories {
			ids[i] = LedgerCategory{ID: c.ID, Key: c.Key, CreatedAt: now}
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&ids).Error; err != nil {
			return err
		}
		taxonomy := Taxonomy{Slug: contextledger.StarterTaxonomy, Name: "Coding", Builtin: true,
			Description: "What the context of a coding agent is made of."}
		if err := tx.Where("slug = ?", taxonomy.Slug).FirstOrCreate(&taxonomy).Error; err != nil {
			return err
		}
		version := TaxonomyVersion{TaxonomyID: taxonomy.ID, Version: 1, PublishedAt: &now}
		created := tx.Where("taxonomy_id = ? AND version = ?", taxonomy.ID, 1).FirstOrCreate(&version)
		if created.Error != nil {
			return created.Error
		}
		if created.RowsAffected == 0 {
			return nil
		}
		rows := make([]TaxonomyCategory, len(contextledger.StarterCategories))
		for i, c := range contextledger.StarterCategories {
			rows[i] = TaxonomyCategory{TaxonomyVersionID: version.ID, CategoryID: c.ID, Name: c.Name,
				Description: c.Description, Position: i}
			if c.Parent != 0 {
				parent := c.Parent
				rows[i].ParentID = &parent
			}
		}
		if err := tx.Create(&rows).Error; err != nil {
			return err
		}
		return tx.Model(&taxonomy).Update("current_version_id", version.ID).Error
	})
	if err != nil {
		return fmt.Errorf("seeding the starter taxonomy: %w", err)
	}
	return nil
}
