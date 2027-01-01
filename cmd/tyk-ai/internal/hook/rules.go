package hook

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/cliflags"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/userdir"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// The reasons why the rules are not those of a current bundle.
const (
	GapMissing  = "rules_missing" // nobody is signed in, or Studio has not served any yet
	GapExpired  = "rules_expired"
	GapInvalid  = "rules_invalid"
	GapRollback = "rollback" // the bundle is from before the seed
)

// Seed is what the machine pack installed.
type Seed struct {
	// Studio is its normalized address.
	Studio string
	keys   map[string]ed25519.PublicKey
	bundle *toolrule.Bundle
}

// ErrNoSeed: nothing says which rules there are. The client's own setting for
// a hook that fails decides (onFailure, failClosed).
var ErrNoSeed = errors.New("the tool rules of this machine are not installed")

// ReadSeed reads the seed file at path for an agent.
func ReadSeed(path, agent string) (*Seed, error) {
	raw, err := userdir.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s is missing", ErrNoSeed, path)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoSeed, err)
	}
	s, b, err := toolrule.ParseSeed(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrNoSeed, path, err)
	}
	if b.AgentType != AgentType(agent) {
		return nil, fmt.Errorf("%w: %s is for %q", ErrNoSeed, path, b.AgentType)
	}
	studio, err := cliflags.StudioFrom(`"studio"`, s.Studio)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrNoSeed, path, err)
	}
	return &Seed{Studio: studio, keys: s.Keys, bundle: b}, nil
}

// Cache is the rules that Studio served to a login, in a directory
// (userdir.Dir.Rules). The user can write to it, so nothing in it counts without a
// signature.
type Cache struct {
	Dir string
	// Login is the ID of the sign-in (login.Manager.Login), "" if there is none.
	// The bundle of another one does not count: its user may be another.
	Login string
}

// cached is the file of the last bundle.
type cached struct {
	Login  string          `json:"login"`
	ETag   string          `json:"etag"`
	Bundle json.RawMessage `json:"bundle"`
}

func (c Cache) bundlePath() string { return filepath.Join(c.Dir, "bundle.json") }

// keysPath has the bundles that named a key that the seed does not have, oldest
// first.
func (c Cache) keysPath() string { return filepath.Join(c.Dir, "keys.json") }

func (c Cache) announcing() (out []json.RawMessage) {
	raw, err := userdir.ReadFile(c.keysPath())
	if err != nil || json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

// trusted are the keys that may sign bundles: those of the seed, and those that
// a bundle names that one of them signed.
func (c Cache) trusted(s *Seed) map[string]ed25519.PublicKey {
	keys := maps.Clone(s.keys)
	for _, raw := range c.announcing() {
		more, err := toolrule.AnnouncedKeys(raw, keys)
		if err != nil {
			continue
		}
		learn(keys, more)
	}
	return keys
}

// learn adds what is new in more to keys. The key that an id stands for never
// changes.
func learn(keys, more map[string]ed25519.PublicKey) (learned bool) {
	for id, key := range more {
		if _, ok := keys[id]; !ok {
			keys[id], learned = key, true
		}
	}
	return learned
}

// read returns the bundle in the cache if it is in force, or why there is none.
func (c Cache) read(s *Seed, now time.Time) (b *toolrule.Bundle, etag, gap string) {
	raw, err := userdir.ReadFile(c.bundlePath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", GapMissing
	}
	var file cached
	if err != nil || json.Unmarshal(raw, &file) != nil {
		return nil, "", GapInvalid
	}
	if file.Login != c.Login {
		return nil, "", GapMissing
	}
	b, err = c.verify(s, file.Bundle, now)
	switch {
	case errors.Is(err, toolrule.ErrExpired):
		return nil, "", GapExpired
	case err != nil:
		return nil, "", GapInvalid
	}
	return b, file.ETag, ""
}

func (c Cache) verify(s *Seed, raw []byte, now time.Time) (*toolrule.Bundle, error) {
	b, err := toolrule.Verify(raw, c.trusted(s), now)
	if err != nil {
		return nil, err
	}
	if b.AgentType != s.bundle.AgentType {
		return nil, fmt.Errorf("the tool rules are for %q", b.AgentType)
	}
	if _, err := toolrule.NewSet(b.Rules); err != nil {
		return nil, err
	}
	return b, nil
}

// ETag is that of the bundle in the cache, "" if it is not in force.
func (c Cache) ETag(s *Seed, now time.Time) string {
	_, etag, _ := c.read(s, now)
	return etag
}

// Save replaces the bundle in the cache with one that Studio has just served,
// also if that is the older one: the rules of a user can go back to earlier
// ones, such as when an assignment is removed.
func (c Cache) Save(s *Seed, raw []byte, etag string, now time.Time) error {
	b, err := c.verify(s, raw, now)
	if err != nil {
		return err
	}
	if learn(c.trusted(s), b.Keys) {
		// Before the bundle: the next one may be signed with the new key.
		list, err := json.Marshal(append(c.announcing(), raw))
		if err != nil {
			return err
		}
		if err := userdir.WriteFile(c.keysPath(), list); err != nil {
			return err
		}
	}
	file, err := json.Marshal(cached{Login: c.Login, ETag: etag, Bundle: raw})
	if err != nil {
		return err
	}
	return userdir.WriteFile(c.bundlePath(), file)
}

// DropOther deletes the bundle if it is that of another login.
func (c Cache) DropOther() error {
	raw, err := userdir.ReadFile(c.bundlePath())
	var file cached
	if err != nil || json.Unmarshal(raw, &file) == nil && file.Login == c.Login {
		return nil
	}
	return c.Drop()
}

// Drop deletes the bundle. The keys stay: the next one may need them.
func (c Cache) Drop() error {
	if err := os.Remove(c.bundlePath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// rules are what decides about a call.
type rules struct {
	from *toolrule.Bundle
	set  *toolrule.Set
	mcp  *toolrule.MCPRules
	// closed are the fail-closed rules: they also deny what they cannot decide.
	closed      *toolrule.Set
	closedKinds map[permission.Kind]bool
	// restricted are the kinds that some rule denies or asks about.
	restricted map[permission.Kind]bool
	// gap is why these are not the rules of a current bundle.
	gap string
}

// failClosed reports whether a rule also denies when it cannot be decided. An
// unknown value is that of a newer Studio.
func failClosed(r toolrule.Rule) bool {
	return r.OnUnavailable != "" && r.OnUnavailable != toolrule.Allow && r.Mode != toolrule.LogOnly
}

func newRules(b *toolrule.Bundle, gap string) (*rules, error) {
	r := &rules{from: b, mcp: b.MCP, gap: gap, closedKinds: map[permission.Kind]bool{}, restricted: map[permission.Kind]bool{}}
	var closed []toolrule.Rule
	for _, rule := range b.Rules {
		p, err := permission.Parse(rule.Rule)
		if err != nil {
			return nil, err
		}
		if rule.Outcome != toolrule.Allow {
			r.restricted[p.Kind] = true
		}
		if failClosed(rule) {
			rule.Outcome = toolrule.Deny
			closed = append(closed, rule)
			r.closedKinds[p.Kind], r.restricted[p.Kind] = true, true
		}
	}
	if b.MCP != nil {
		r.restricted[permission.MCP] = true
	}
	var err error
	if r.set, err = toolrule.NewSet(b.Rules); err != nil {
		return nil, err
	}
	r.closed, err = toolrule.NewSet(closed)
	return r, err
}

// load returns the rules in force. The seed's are, however old, if Studio has
// served none yet or only older ones. If those that it served have expired or
// cannot be verified, only the seed's fail-closed rules are.
func load(s *Seed, c Cache, now time.Time) (*rules, error) {
	b, _, gap := c.read(s, now)
	if b != nil && !b.IssuedAt.Before(s.bundle.IssuedAt) {
		return newRules(b, "")
	}
	if b != nil {
		gap = GapRollback
	}
	if gap == GapRollback || gap == GapMissing {
		return newRules(s.bundle, gap)
	}
	return onlyClosed(s, gap)
}

func onlyClosed(s *Seed, gap string) (*rules, error) {
	r, err := newRules(s.bundle, gap)
	if err != nil {
		return nil, err
	}
	r.set, r.mcp, r.restricted = r.closed, nil, r.closedKinds
	return r, nil
}

// blocks reports whether a fail-closed rule could be about a call of a kind, or
// about any call if the kind is not known yet.
func (r *rules) blocks(kind permission.Kind) bool {
	if kind == "" {
		return len(r.closedKinds) > 0
	}
	return r.closedKinds[kind]
}
