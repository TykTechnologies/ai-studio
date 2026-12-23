// Package contextledger is the contract of the context ledger (TAS-103): a
// record, without content, of what the context of each coding agent call was
// made of. It defines the fingerprint rules (FPVersion), the numbers stored
// in the ledger's columns and the interfaces its parts meet at. The tables
// are in models/ledger.go.
//
// The ledger covers Anthropic Messages, OpenAI Chat Completions and
// Responses, and Google generateContent, except calls that refer to context
// the vendor stores (FPVersion lists them). A call to any other API, such as
// Google's Interactions, has no ledger row either: readers count it as not
// covered, never as zero tokens and never as a first call.
package contextledger

import (
	"context"
	"time"
)

// Wire formats the ledger covers, with the names of guardrails/segments.
const (
	FormatAnthropic       = "anthropic"
	FormatOpenAI          = "openai"
	FormatOpenAIResponses = "openai_responses"
	FormatGoogleAI        = "google_ai"
)

// The types below are stored as small integers. Their numbers never change
// and are never used again for something else; 0 is not used, so a missing
// value cannot pass for a real one.

// Kind is what a block is.
type Kind int16

const (
	KindToolDef    Kind = 1
	KindText       Kind = 2
	KindToolCall   Kind = 3
	KindToolResult Kind = 4
	KindReasoning  Kind = 5
	KindClientMeta Kind = 6 // metadata the harness puts in the prompt, not an instruction
	KindOther      Kind = 7
)

var kindNames = map[Kind]string{
	KindToolDef: "tool_def", KindText: "text", KindToolCall: "tool_call", KindToolResult: "tool_result",
	KindReasoning: "reasoning", KindClientMeta: "client_meta", KindOther: "other",
}

// String is the kind's name in a fingerprint.
func (k Kind) String() string { return kindNames[k] }

// Role is whose block it is.
type Role int16

const (
	RoleNone      Role = 1 // top-level tools
	RoleSystem    Role = 2
	RoleDeveloper Role = 3
	RoleUser      Role = 4
	RoleAssistant Role = 5
)

var roleNames = map[Role]string{
	RoleNone: "", RoleSystem: "system", RoleDeveloper: "developer", RoleUser: "user", RoleAssistant: "assistant",
}

// String is the role's name in a fingerprint.
func (r Role) String() string { return roleNames[r] }

// Form is what a block's body is. It is part of the fingerprint and not
// stored.
type Form string

const (
	FormText      Form = "text"
	FormJSON      Form = "json" // canonical JSON
	FormErrorText Form = "error_text"
	FormErrorJSON Form = "error_json"
)

// Part is where in a call a block is.
type Part int16

const (
	PartStatic Part = 1 // tools and system prompt
	PartInput  Part = 2 // a message block of the request
	PartOutput Part = 3 // a block of the response
)

// Delta is how a call's messages relate to its parent's.
type Delta int16

const (
	// DeltaFirst: no call the edge knows shares a prefix, or none whose tokens
	// this one's can be built on: it went to another model, or its total is
	// less than its kept blocks took. Every block has a row. After a restart, or
	// on another replica, that can be a call in the middle of a session.
	DeltaFirst Delta = 1
	// DeltaAppend: the messages start with all of the parent's; only the
	// blocks after them have rows.
	DeltaAppend Delta = 2
	// DeltaRewrite: the messages share KeptBlocks blocks with the parent and
	// then differ (compaction, edited history); the blocks after the shared
	// ones have rows.
	DeltaRewrite Delta = 3
)

// Source is what classified a block.
type Source int16

const (
	SourceRule  Source = 1 // a structural rule
	SourceCache Source = 2 // the dictionary of known fingerprints
	SourceModel Source = 3 // the classifier model
)

// MaxBlocks is the most rows the hub takes for one call. A client's request
// with more is not covered.
const MaxBlocks = 20000

// MaxCacheMarkers bounds the cache markers kept of a call; the rest are left
// out. The vendors allow four.
const MaxCacheMarkers = 8

// MarkerPart is what a CacheMarker's Block counts in.
type MarkerPart string

const (
	MarkerOnRequest  MarkerPart = "request" // an automatic, moving marker; Block is 0
	MarkerInStatic   MarkerPart = "static"
	MarkerInMessages MarkerPart = "messages"
)

// CacheMarker is a cache breakpoint of a request: on or inside the block with
// the 0-based index Block of its part. TTLSeconds is 0 when none was given.
type CacheMarker struct {
	Part       MarkerPart `json:"part"`
	Block      int        `json:"block"`
	TTLSeconds int        `json:"ttl_seconds"`
}

// Classification is the category of a block and what decided it.
type Classification struct {
	Category          CategoryID
	TaxonomyVersionID uint
	Source            Source
	// LLMID and Confidence (0 to 1) are set for SourceModel.
	LLMID      uint
	Confidence float32
}

// Classifier is a tier of classification after the structural rules (Rule):
// the dictionary, or the classifier model. Tiers are asked in that order until
// one answers. ok is false when this tier cannot place the block.
type Classifier interface {
	Classify(ctx context.Context, b Block, fp Hash) (c Classification, ok bool, err error)
}

// Partition is a daily partition of a raw ledger table: the rows with
// From <= called_at < To.
type Partition struct {
	Table    string
	From, To time.Time
}

// Sink archives raw ledger rows before their partition is dropped. Archive
// runs in the partition maintainer's pre-drop hook, so it returns when ctx is
// done and can be repeated, also at the same time on another replica: what is
// already archived and verified is skipped. The partition is dropped only
// after it has returned nil.
type Sink interface {
	Name() string
	Archive(ctx context.Context, p Partition) error
}

// Level is the data a what-if lever needs.
type Level string

const (
	LevelRollup  Level = "rollup"
	LevelLedger  Level = "ledger"
	LevelPayload Level = "payload" // captured request bodies
)

// Lever is a change a what-if run applies to recorded calls. A lever whose
// Level is missing for a call is skipped, with the reason in the result.
type Lever interface {
	ID() string
	Level() Level
}
