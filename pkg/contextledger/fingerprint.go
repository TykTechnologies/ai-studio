package contextledger

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"sort"
)

// FPVersion is the version of the rules below. They are fixed once a release
// has them: a stored fingerprint can only be compared with one made by the same
// rules and the same key, so any later change needs a new version. Rows of another
// version or key id never match; a call that finds only such rows is a
// first call.
//
// # fp_version 1
//
// The input is a request body in the format the caller spoke, as the
// gateway sends it on: after filters and plugins, before any translation to
// another vendor's format. ReadRequest reads it. testdata/fp1/reference.py
// implements the rules on its own and wrote the vectors in
// testdata/fp1/vectors.json; every implementation must reproduce them, and
// FuzzReference compares the two on other bodies.
//
// # What is not covered
//
// A call has no ledger row, and counts in Calls but not in CoveredCalls, when
//
//   - its body refers to context the vendor stores, which the gateway cannot
//     see: a Responses previous_response_id, conversation or prompt, an
//     item_reference, an item with neither a type nor a role (an
//     item_reference may leave out its type), a reasoning item with neither
//     encrypted_content nor content, or an image_generation_call without a
//     result; an audio of an earlier chat message; Google's cachedContent.
//     Anthropic has no such member. A Bedrock prompt named in place of the
//     model is one too, but is not in the body: the gateway checks for it.
//     (Codex sends none of these over HTTP; it sends the whole context.)
//   - its body is not a JSON object in UTF-8, is nested more than 512 deep, or
//     has a member read here of another type than the vendor documents. A
//     null member is an absent one.
//   - the name of one of its blocks, in full as below, is longer than
//     MaxNameBytes in UTF-8 or has a U+0000. Names are stored, and Postgres
//     takes neither.
//   - it names no session, or is a call to another API.
//
// Some context stays unseen in covered calls, and its tokens are shared out
// over the blocks that are there: what the vendor adds for its own server
// tools, MCP servers, vector stores and containers, and the results of
// built-in tools the vendor keeps. A file or image the request names by id or
// URL is one block, equal as long as its reference is.
//
// # Blocks
//
// The body is read in the vendor's cache order (tools, system, messages) as
// blocks of (kind, role, name, form, body). The form is text or json, and
// error_text or error_json for a tool result with is_error true; so a text
// never equals JSON that looks the same.
//
// Only the members named here are read. Ignored on purpose, besides cache
// markers: ids, status, caller, annotations, citations of a text, logprobs,
// phase, Google's thoughtSignature, the text of reasoning that has a
// signature, and a chat message's name.
//
//   - tool_def: one per tool; a chat request's functions follow its tools. A
//     namespace is one block without its tools and one for each of them,
//     named "<namespace>/<tool>". Body: JSON of the definition as sent. The
//     name of a tool that has none is its type. In a Google tool every
//     function declaration is a block, and every other member one with that
//     name and its value as the body.
//   - client_meta: a text of the Anthropic system prompt of one line that
//     starts with "x-anthropic-billing-header:".
//   - text: the decoded text, untouched.
//   - tool_call: name is the tool's, after its namespace or server_name and a
//     "/" if it has one. Body is the arguments (arguments, input or args):
//     text when they are a string, else JSON; text "" for none. A
//     tool_search_call is named "tool_search". Any other item whose type ends
//     in _call has the item as its body, and its type for a missing name.
//   - tool_result: body is the content (content or output). A string and a
//     list of one text element are both that text, no content is text "", and
//     anything else is JSON, without the ids and state members of the list's
//     elements. The body of a tool_search_output is its tools. Google's has
//     the function's name, and as body the functionResponse without its id
//     and name; the others have no name.
//   - reasoning: body is the text of the first non-empty of signature, data and
//     encrypted_content, else JSON of the element without its type. A Google
//     part with thought true, and a chat message's reasoning_content (or
//     reasoning, without one), is reasoning with that text.
//   - other: name is the element's type, body the element. A chat message's
//     refusal is one named "refusal" with that text. A Google part has no
//     type: its name is its member names, sorted and joined with commas.
//
// Empty texts and empty reasoning texts are left out, with their markers.
// Where a body is an element or item, its ids and state members are left out:
// id, tool_use_id, call_id, tool_call_id, status, caller, annotations,
// logprobs and phase, on the element itself and not deeper.
//
// The blocks of a chat message come in the order reasoning, content, refusal,
// tool_calls, function_call. Google accepts a lone object where it documents a
// list, and snake_case for camelCase; for the members read here both are the
// same, camelCase first, while a body or name keeps the spelling sent.
//
// Role is the message's: system, developer or assistant (also for model), and
// user for any other. Responses items without one are user for *_output items
// and assistant for the rest. Top-level tools have none; system prompts and
// instructions have system.
//
// The blocks of a response are those its message has when it is sent back:
// Anthropic's content, the message of every choice, the output items, the
// content of every candidate. A streamed response is assembled first.
// Reasoning and an image_generation_call with only an id are allowed there. A
// call is not covered when its response cannot be read, for one of the other
// reasons above.
//
// Cache markers are cache_control and prompt_cache_breakpoint. They are
// removed, and counted, only where a vendor accepts one: on the Anthropic
// request, a tool (and its function or custom object), a content element or
// Responses item, a chat tool message or tool call, the elements of a tool
// result's list, the tools of a tool_search_output, and the elements of an
// element's source.content. Anywhere else, and in Google's format, these
// names are data. The markers of a block come in the order the places are
// listed in, cache_control first. A ttl counts when it is one to six digits
// and s, m or h.
//
// Canonical JSON has no white space, keys sorted by their UTF-8 bytes,
// numbers as written, and strings with only ", \ and the control characters
// below U+0020 escaped (\b \f \n \r \t, else \u00xx in lower case). A lone
// surrogate is U+FFFD. Of a repeated key, compared after that, the last value
// counts, at the place of the first.
//
// # Static part and message part
//
// Static blocks are the top-level tools, the system prompt or instructions
// and, for the OpenAI formats, the blocks before the first message or item
// whose role is not system or developer, whether or not that one has any
// content. An additional_tools item does not end the static part. The rest
// are message blocks.
//
// # Hashes
//
// H(fields...) is the first 16 bytes of HMAC-SHA-256 under the installation's
// key over the fields, each preceded by its length as 8 bytes, little endian.
//
//   - Fingerprint of a block: H("fp1", kind, role, name, form, body). For a
//     tool_call named Bash (Claude Code) or bash (GitHub Copilot CLI) whose
//     body is a JSON object, also one in a text, body is that object in
//     canonical JSON without its description: a label for the user, which
//     differs between calls that run the same command.
//   - Chain over the message blocks: c(0) is 16 zero bytes and
//     c(i) = H("ch1", c(i-1), fp(i)). The chain hash of a call is its last c.
//     Two calls share the message prefix of length i when their c(i) agree.
//   - Static set: H("ss1", fps...) of the static blocks in ascending order.
//   - Static digest: H("sd1", kind, role, json, ...) of the static blocks in
//     the order sent. json is the element without its markers, in canonical
//     JSON except that its keys keep the order they were sent in: the tool, the
//     content element, {"type":"text","text":...} for a string, a Google part,
//     and {name: value} for a Google tool that is no function. Equal sets with
//     different digests mean reordered tools or keys.
//   - Settings digest: H("se1", json), json being the canonical JSON object of
//     the request settings that are present and can invalidate a vendor's
//     cache (CacheSettings), by path.
//   - prompt_cache_key digest: H("pk1", key); an empty key is none.
//   - Tool reference: the first 8 bytes of H("tr1", id) of the vendor's tool
//     call id, which links a tool result to its call.
//
// client_meta blocks are left out of the static set and the static digest:
// the harness changes them between threads. A call has a row for its
// client_meta block when its parent had none or another one, whichever call
// holds the rows of the other static blocks.
const FPVersion = 1

// MaxNameBytes is the longest Block.Name; LedgerBlock.Name has room for it.
const MaxNameBytes = 255

// CacheSettings are the request members of each format, by path, that the
// settings digest covers: those the vendors document as changing the cached
// prefix (checked 2026-12-22), and tool choice for every vendor. The model is
// a column of its own.
var CacheSettings = map[string][]string{
	FormatAnthropic: {"tool_choice", "thinking", "output_config", "output_format", "speed", "context_management",
		"container.skills"},
	FormatOpenAI: {"tool_choice", "parallel_tool_calls", "reasoning_effort", "verbosity", "response_format",
		"prompt_cache_options"},
	FormatOpenAIResponses: {"tool_choice", "parallel_tool_calls", "reasoning", "text", "context_management",
		"prompt_cache_options"},
	// Read in snake_case too, but always hashed under these names.
	FormatGoogleAI: {"toolConfig", "generationConfig.thinkingConfig", "generationConfig.responseSchema",
		"generationConfig.responseJsonSchema", "generationConfig.responseMimeType"},
}

// Hash is a keyed hash of this package: a fingerprint, a chain hash or a
// digest.
type Hash [16]byte

// KeySize is the size of a fingerprint key.
const KeySize = 32

// Key is an installation's fingerprint key. The secret is never logged,
// returned by an API or stored in the clear.
type Key struct {
	id     uint32
	secret []byte
}

// NewKey returns the key with the given id, which is at least 1.
func NewKey(id uint32, secret []byte) (*Key, error) {
	if id == 0 || len(secret) != KeySize {
		return nil, errors.New("contextledger: a fingerprint key needs an id and 32 bytes")
	}
	return &Key{id: id, secret: bytes.Clone(secret)}, nil
}

// ID is the key id stored beside every hash.
func (k *Key) ID() uint32 { return k.id }

// String keeps the secret out of logs.
func (k *Key) String() string { return "contextledger.Key" }

// GoString keeps the secret out of logs.
func (k *Key) GoString() string { return k.String() }

func (k *Key) hash(tag string, fields ...[]byte) (h Hash) {
	mac := hmac.New(sha256.New, k.secret)
	var size [8]byte
	write := func(b []byte) {
		binary.LittleEndian.PutUint64(size[:], uint64(len(b)))
		mac.Write(size[:])
		mac.Write(b)
	}
	write([]byte(tag))
	for _, f := range fields {
		write(f)
	}
	copy(h[:], mac.Sum(nil))
	return h
}

// Block is a block of a request. It holds content: it stays in memory on
// the gateway and is never stored, sent or logged.
type Block struct {
	Kind Kind
	Role Role
	Name string
	Form Form
	Body string
	// ToolID is the vendor's id of a tool call, on the call and its result,
	// for ToolRef. It is not part of the fingerprint.
	ToolID string

	covered string // what the fingerprint covers of Body, "" for all of it
	found   bool   // Body is the tools of a tool_search_output
}

// Fingerprint is the fingerprint of b.
func (k *Key) Fingerprint(b Block) Hash {
	body := b.Body
	if b.covered != "" {
		body = b.covered
	}
	return k.hash("fp1", []byte(b.Kind.String()), []byte(b.Role.String()), []byte(b.Name), []byte(b.Form), []byte(body))
}

// Chain extends the chain hash prev, the zero Hash at the start, by the
// next message block's fingerprint.
func (k *Key) Chain(prev, fp Hash) Hash { return k.hash("ch1", prev[:], fp[:]) }

// StaticSet is the hash of the static blocks' fingerprints, whatever their
// order. Leave out client_meta blocks.
func (k *Key) StaticSet(fps []Hash) Hash {
	fields := make([][]byte, len(fps))
	for i := range fps {
		fields[i] = fps[i][:]
	}
	sort.Slice(fields, func(i, j int) bool { return bytes.Compare(fields[i], fields[j]) < 0 })
	return k.hash("ss1", fields...)
}

// StaticElement is a static block as sent: JSON is the element with its keys
// in the order they were sent.
type StaticElement struct {
	Kind Kind
	Role Role
	JSON []byte
}

// StaticDigest is the hash of the static blocks in the order sent. Leave out
// client_meta blocks.
func (k *Key) StaticDigest(elems []StaticElement) Hash {
	fields := make([][]byte, 0, 3*len(elems))
	for _, e := range elems {
		fields = append(fields, []byte(e.Kind.String()), []byte(e.Role.String()), e.JSON)
	}
	return k.hash("sd1", fields...)
}

// Settings is the hash of the canonical JSON object of the CacheSettings a
// request has.
func (k *Key) Settings(canonical []byte) Hash { return k.hash("se1", canonical) }

// PromptCacheKey is the hash of a request's prompt_cache_key.
func (k *Key) PromptCacheKey(value string) Hash { return k.hash("pk1", []byte(value)) }

// ToolRefSize is the length of a ToolRef in bytes, half that of a Hash.
const ToolRefSize = 8

// ToolRef is the reference of a vendor's tool call id.
func (k *Key) ToolRef(id string) [ToolRefSize]byte {
	h := k.hash("tr1", []byte(id))
	return [ToolRefSize]byte(h[:ToolRefSize])
}
