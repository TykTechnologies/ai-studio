package googleai

// Tyk: this file is not in upstream langchaingo.
//
// Gemini 3 models attach a thoughtSignature to each functionCall part they
// return and refuse a later turn whose functionCall parts come back without
// it. The generative-ai-go client has no field for the signature (its Part and
// FunctionCall types drop it when decoding), so the proxy carries it past the
// client on the loopback hop: the HTTP transport moves a part's signature into
// the call's args under ThoughtSignatureArg on the way in, and back out on the
// way to the API. In between, this package moves it from the args into the
// tool call's ID, which OpenAI-shaped clients echo back unchanged, and from the
// ID into the args when the call is sent again.

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// ThoughtSignatureArg is the args key that holds a functionCall part's
// thoughtSignature between the HTTP transport and this package. It never
// reaches a caller or the API.
const ThoughtSignatureArg = "__tyk_thought_signature"

// signatureIDPrefix marks a tool call ID that carries a thought signature:
// call_gs1_{8 hex}_{base64url(signature)}.
const signatureIDPrefix = "call_gs1_"

// MaxThoughtSignatureBytes caps a signature read back from a tool call ID,
// far above what Gemini sends. A larger one is treated as absent.
const MaxThoughtSignatureBytes = 64 << 10

// EncodeSignatureID returns a tool call ID carrying sig. The random part keeps
// IDs unique within a turn.
func EncodeSignatureID(sig string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return signatureIDPrefix + hex.EncodeToString(b[:]) + "_" + base64.RawURLEncoding.EncodeToString([]byte(sig))
}

// DecodeSignatureID returns the thought signature a tool call ID carries, or
// ok false for any other ID: one without the prefix, a malformed one (the
// random part must be 8 hex digits, the rest strict unpadded base64url) or one
// whose signature is empty or over MaxThoughtSignatureBytes.
func DecodeSignatureID(id string) (sig string, ok bool) {
	rest, found := strings.CutPrefix(id, signatureIDPrefix)
	if !found {
		return "", false
	}
	random, encoded, found := strings.Cut(rest, "_")
	if !found || encoded == "" || len(random) != 8 {
		return "", false
	}
	if _, err := hex.DecodeString(random); err != nil {
		return "", false
	}
	if base64.RawURLEncoding.DecodedLen(len(encoded)) > MaxThoughtSignatureBytes {
		return "", false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(raw) == 0 {
		return "", false
	}
	return string(raw), true
}

// ShortSignatureID is a signed tool call ID without its signature
// (call_gs1_{8 hex}), for a vendor other than Gemini, whose IDs are limited
// in length (OpenAI's to 40 characters). The same ID always shortens to the
// same string, so a tool call and its result still pair up. Any other ID is
// returned as it is.
func ShortSignatureID(id string) string {
	rest, found := strings.CutPrefix(id, signatureIDPrefix)
	if !found {
		return id
	}
	random, _, found := strings.Cut(rest, "_")
	if !found || len(random) != 8 {
		return id
	}
	return signatureIDPrefix + random
}

// ToolCallIDFromArgs takes the thought signature a transport put in a
// function call's args (under ThoughtSignatureArg) and returns the args
// without it and the call's tool call ID: one carrying the signature
// (EncodeSignatureID), or a plain one (NewToolCallID) when there is none.
// Used by the Google AI and the Vertex driver.
func ToolCallIDFromArgs(args map[string]any) (map[string]any, string) {
	id := ""
	if sig, ok := args[ThoughtSignatureArg].(string); ok {
		rest := make(map[string]any, len(args))
		for k, a := range args {
			if k != ThoughtSignatureArg {
				rest[k] = a
			}
		}
		args = rest
		if sig != "" {
			id = EncodeSignatureID(sig)
		}
	}
	if id == "" {
		id = NewToolCallID()
	}
	return args, id
}

// ArgsWithSignature returns a function call's args for the request, with the
// thought signature its tool call ID carries under ThoughtSignatureArg, for
// the transport to restore on the part. A value a client put under the
// reserved key itself counts only if it is a usable signature, and an ID's
// signature takes precedence. Used by the Google AI and the Vertex driver.
func ArgsWithSignature(id string, args map[string]any) map[string]any {
	if v, present := args[ThoughtSignatureArg]; present {
		delete(args, ThoughtSignatureArg)
		if sig, ok := usableSignature(v); ok {
			args[ThoughtSignatureArg] = sig
		}
	}
	if sig, ok := DecodeSignatureID(id); ok {
		if args == nil {
			args = map[string]any{}
		}
		args[ThoughtSignatureArg] = sig
	}
	return args
}

// usableSignature reports whether sig may be sent as a thought signature: a
// non-empty string of at most MaxThoughtSignatureBytes.
func usableSignature(v any) (string, bool) {
	sig, ok := v.(string)
	return sig, ok && sig != "" && len(sig) <= MaxThoughtSignatureBytes
}

// StripThoughtSignatureArg removes ThoughtSignatureArg from a call's JSON
// arguments, for a vendor other than Gemini: the key is the proxy's own and
// never meant for a tool. Arguments without it, or that are not a JSON
// object, are returned as they are.
func StripThoughtSignatureArg(arguments string) string {
	if !strings.Contains(arguments, ThoughtSignatureArg) {
		return arguments
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return arguments
	}
	if _, ok := args[ThoughtSignatureArg]; !ok {
		return arguments
	}
	delete(args, ThoughtSignatureArg)
	out, err := json.Marshal(args)
	if err != nil {
		return arguments
	}
	return string(out)
}

// NewToolCallID returns an ID for a tool call that carries no thought
// signature (call_{16 hex}). The Gemini API gives function calls no ID, and
// callers such as Studio Chat pair a call with its result by ID and skip a
// call without one.
func NewToolCallID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "call_" + hex.EncodeToString(b[:])
}
