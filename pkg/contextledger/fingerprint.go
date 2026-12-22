package contextledger

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"sort"
)

// FPVersion is the version of the rules below. They are fixed: a stored
// fingerprint can only be compared with one made by the same rules and the
// same key, so any change to them needs a new version. Rows of another
// version or key id never match; a call that finds only such rows is a
// first call.
//
// # fp_version 1
//
// The input is a request body in the format the caller spoke, as the
// gateway sends it on: after filters and plugins, before any translation to
// another vendor's format. Formats: Anthropic Messages, OpenAI Chat
// Completions, OpenAI Responses, Google generateContent. A body that is not
// one of these, or cannot be parsed, has no ledger row.
//
// testdata/fp1/reference.py implements the rules on its own and wrote the
// vectors in testdata/fp1/vectors.json, which every implementation must
// reproduce.
//
// Blocks. The body is read in the vendor's cache order (tools, system,
// messages) as blocks of (kind, role, name, body). Only the members named
// here are read; everything else on an element is ignored, so ids, status
// and similar members never change a fingerprint.
//
//   - tool_def: one per tool. A namespace is one block without its tools and
//     one for each of them, named "<namespace>/<tool>". Body: canonical JSON
//     of the definition as sent. The name of a tool that has none is its type.
//   - client_meta: a system text of one line that starts with
//     "x-anthropic-billing-header:" (Anthropic only).
//   - text: body is the decoded text, untouched. Empty texts are left out.
//   - tool_call: name is the tool's (with its namespace), body the arguments:
//     as sent when they are a string (OpenAI), else canonical JSON. A
//     tool_search_call is named "tool_search".
//   - tool_result: body is the content. A string and a list of one text part
//     are both that text; no content is ""; anything else is canonical JSON
//     without the ids and state members of the list's elements. Google's has
//     the function's name; the others have none. The body of a
//     tool_search_output is its tools.
//   - reasoning: body is the first non-empty of signature, data and
//     encrypted_content, else canonical JSON of what is left without the type.
//     A Google part with thought true, and an OpenAI chat message's
//     reasoning_content, is reasoning with that text.
//   - other: name is the element's type, body its canonical JSON without ids
//     and state members. A Google part has no type: its name is its member
//     names, sorted and joined with commas, without thoughtSignature.
//
// Ids and state members are id, tool_use_id, call_id, tool_call_id, status,
// caller, annotations, logprobs and phase. Cache markers (cache_control,
// prompt_cache_breakpoint) are removed at every depth. Google accepts a lone
// object where it documents a list, and snake_case for camelCase; both read
// the same.
//
// Role is the message's: system, developer or assistant (also for model), and
// user for any other. Responses items without one are user for *_output items and
// assistant for the rest. Top-level tools have none; system prompts and
// instructions have system.
//
// Canonical JSON has no white space, keys sorted by their UTF-8 bytes,
// numbers as written, and strings with only ", \ and control characters
// escaped (\b \f \n \r \t, else \u00xx in lower case). A lone surrogate is
// U+FFFD. Of a repeated key, the last value counts, at the place of the first.
//
// Static part and message part. Static blocks are the top-level tools, the
// system prompt or instructions and, for the OpenAI formats, the system,
// developer and additional_tools entries before the first other message.
// The rest are message blocks.
//
// Hashes. H(fields...) is the first 16 bytes of HMAC-SHA-256 under the
// installation's key over the fields, each preceded by its length as 8 bytes,
// little endian.
//
//   - Fingerprint of a block: H("fp1", kind, role, name, body).
//   - Chain over the message blocks: c(0) is 16 zero bytes and
//     c(i) = H("ch1", c(i-1), fp(i)). The chain hash of a call is its last c.
//     Two calls share the message prefix of length i when their c(i) agree.
//   - Static set: H("ss1", fps...) of the static blocks in ascending order.
//   - Static digest: H("sd1", kind, role, json, ...) of the static blocks in
//     the order sent, where json is the element in canonical JSON except that
//     its keys keep the order they were sent in. Equal sets with different
//     digests mean reordered tools or keys.
//   - Settings digest: H("se1", json), json being the canonical JSON object of
//     the request settings that are present and can invalidate a vendor's
//     cache (CacheSettings), by path.
//   - prompt_cache_key digest: H("pk1", key).
//   - Tool reference: the first 8 bytes of H("tr1", id) of the vendor's tool
//     call id, which links a tool result to its call.
//
// client_meta blocks are left out of the static set and the static digest:
// the harness changes them between threads. Their own rows show a change.
const FPVersion = 1

// CacheSettings are the request members of each format, by path, that the
// settings digest covers: those the vendors document as changing the cached
// prefix (checked 2026-12-22), and tool choice for every vendor. The model is
// a column of its own.
var CacheSettings = map[string][]string{
	FormatAnthropic: {"tool_choice", "thinking", "output_config", "speed", "context_management"},
	FormatOpenAI: {"tool_choice", "parallel_tool_calls", "reasoning_effort", "verbosity", "response_format",
		"prompt_cache_options"},
	FormatOpenAIResponses: {"tool_choice", "parallel_tool_calls", "reasoning", "text", "context_management",
		"prompt_cache_options"},
	FormatGoogleAI: {"toolConfig", "tool_config", "cachedContent", "cached_content",
		"generationConfig.thinkingConfig", "generation_config.thinking_config", "generationConfig.responseSchema",
		"generationConfig.responseMimeType"},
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
	Body string
}

// Fingerprint is the fingerprint of b.
func (k *Key) Fingerprint(b Block) Hash {
	return k.hash("fp1", []byte(b.Kind.String()), []byte(b.Role.String()), []byte(b.Name), []byte(b.Body))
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

// ToolRef is the reference of a vendor's tool call id.
func (k *Key) ToolRef(id string) [8]byte {
	h := k.hash("tr1", []byte(id))
	return [8]byte(h[:8])
}
