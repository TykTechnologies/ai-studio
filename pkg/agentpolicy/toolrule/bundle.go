package toolrule

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

const (
	// Lifetime is how long a downloaded bundle counts.
	Lifetime = 7 * 24 * time.Hour
	// ClockTolerance is how far the machine's clock may be off.
	ClockTolerance = 10 * time.Minute
)

// Bundle is the rules of one policy version for one agent type.
type Bundle struct {
	PackID   string `json:"pack_id"`
	Version  string `json:"version"`
	Checksum string `json:"checksum"`
	// AgentType is the id in the agent type catalog. Verify does not know
	// which one the caller is, so the caller has to compare it.
	AgentType string    `json:"agent_type"`
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
	// Keys are the public keys that may sign bundles from now on, by id. Whoever
	// has verified this bundle can trust them. A client that starts from its
	// seed needs this bundle for that, so it has to keep the one that named a
	// key as long as it uses bundles that the key signed.
	Keys  map[string]ed25519.PublicKey `json:"keys,omitempty"`
	Rules []Rule                       `json:"rules"`
	MCP   *MCPRules                    `json:"mcp,omitempty"`
}

var (
	ErrUnknownKey  = errors.New("the tool rules are signed with a key that is not trusted")
	ErrSignature   = errors.New("the signature of the tool rules is not valid")
	ErrExpired     = errors.New("the tool rules have expired")
	ErrNotYetValid = errors.New("the tool rules are from the future; check the clock")
)

// envelope is a signed bundle.
type envelope struct {
	KeyID     string `json:"key_id"`
	Payload   []byte `json:"payload"` // the Bundle as JSON
	Signature []byte `json:"signature"`
}

// signed is what the signature is over. The prefix keeps a signature from
// counting for anything else that the key may sign.
func signed(payload []byte) []byte {
	return append([]byte("tyk-ai-studio tool rules v1\n"), payload...)
}

// Sign returns b with a signature. It refuses a bundle that no client could
// use.
func Sign(b Bundle, keyID string, k ed25519.PrivateKey) ([]byte, error) {
	if keyID == "" || len(k) != ed25519.PrivateKeySize {
		return nil, errors.New("signing tool rules needs a private key and its id")
	}
	if _, err := NewSet(b.Rules); err != nil {
		return nil, err
	}
	for _, r := range b.Rules {
		if r.OnUnavailable != "" && r.OnUnavailable != Allow && r.OnUnavailable != Deny {
			return nil, fmt.Errorf("rule %q: unknown on_unavailable %q", r.ID, r.OnUnavailable)
		}
	}
	if b.MCP != nil && b.MCP.Mode != "" && b.MCP.Mode != Enforce && b.MCP.Mode != LogOnly {
		return nil, fmt.Errorf("unknown MCP mode %q", b.MCP.Mode)
	}
	if !b.ExpiresAt.After(b.IssuedAt) {
		return nil, errors.New("the tool rules expire before they are issued")
	}
	payload, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{KeyID: keyID, Payload: payload, Signature: ed25519.Sign(k, signed(payload))})
}

// Verify returns the bundle in raw if one of the trusted keys, by id, signed
// it and it is in force at now.
func Verify(raw []byte, trusted map[string]ed25519.PublicKey, now time.Time) (*Bundle, error) {
	b, err := verify(raw, trusted)
	switch {
	case err != nil:
		return nil, err
	case now.After(b.ExpiresAt.Add(ClockTolerance)):
		return nil, ErrExpired
	case now.Before(b.IssuedAt.Add(-ClockTolerance)):
		return nil, ErrNotYetValid
	}
	return b, nil
}

// AnnouncedKeys returns the keys that a bundle names, if one of the trusted
// keys signed it. Its dates do not count: an expired bundle still says which
// keys came after its own.
func AnnouncedKeys(raw []byte, trusted map[string]ed25519.PublicKey) (map[string]ed25519.PublicKey, error) {
	b, err := verify(raw, trusted)
	if err != nil {
		return nil, err
	}
	return b.Keys, nil
}

func verify(raw []byte, trusted map[string]ed25519.PublicKey) (*Bundle, error) {
	var e envelope
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, fmt.Errorf("the tool rules cannot be read: %w", err)
	}
	key, ok := trusted[e.KeyID]
	if !ok {
		return nil, ErrUnknownKey
	}
	if len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, signed(e.Payload), e.Signature) {
		return nil, ErrSignature
	}
	b := &Bundle{}
	if err := json.Unmarshal(e.Payload, b); err != nil {
		return nil, fmt.Errorf("the tool rules cannot be read: %w", err)
	}
	return b, nil
}

// Seed is a file that a machine pack installs, writable only for an
// administrator: the rules for as long as there are no newer ones, and what
// the hook trusts.
type Seed struct {
	Studio string `json:"studio"`
	// Keys are the public keys that may sign bundles, by id.
	Keys map[string]ed25519.PublicKey `json:"keys"`
	// Bundle is what Sign returned.
	Bundle json.RawMessage `json:"bundle"`
}

// ParseSeed reads a seed file and checks its bundle, whose dates do not count:
// an old seed is better than none, and must not block every call.
func ParseSeed(raw []byte) (*Seed, *Bundle, error) {
	s := &Seed{}
	// Some editors on Windows put a byte order mark first.
	if err := json.Unmarshal(bytes.TrimPrefix(raw, []byte("\ufeff")), s); err != nil {
		return nil, nil, fmt.Errorf("the seed file cannot be read: %w", err)
	}
	b, err := verify(s.Bundle, s.Keys)
	if err != nil {
		return nil, nil, err
	}
	return s, b, nil
}

var agentTypes = regexp.MustCompile(`^[a-z0-9_]+$`)

// ProgramPath is where tyk-ai is on an operating system (a GOOS). A hook runs it
// by this path, not by its name, so that it is the one that the machine pack has
// checked.
func ProgramPath(os string) string {
	if os == "windows" {
		return `C:\Program Files\tyk-ai\tyk-ai.exe`
	}
	return "/opt/tyk-ai/tyk-ai"
}

// SeedPath is where the seed file for an agent type is on an operating system
// (a GOOS), next to tyk-ai-policy.json. It is fixed: an environment variable
// such as %ProgramFiles% is the user's to change. It is "" for what cannot be
// an agent type, which must not lead to another directory.
func SeedPath(os, agentType string) string {
	if !agentTypes.MatchString(agentType) {
		return ""
	}
	name := "tyk-ai-rules-" + agentType + ".json"
	if os == "windows" {
		return `C:\Program Files\tyk-ai\` + name
	}
	return "/opt/tyk-ai/" + name
}
