package toolrules

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// maxCached bounds the cache of Bundles, which starts over when it is full.
const maxCached = 256

// Signed is a signed bundle for a client.
type Signed struct {
	Raw  []byte
	ETag string
	// PackID and Version are "" without an assigned policy.
	PackID, Version string
}

// Bundles serves the signed bundles. It caches, so a server keeps one.
type Bundles struct {
	db  *gorm.DB
	now func() time.Time

	mu     sync.Mutex
	cached map[bundleKey]*Signed
}

// bundleKey is what the bytes of a bundle depend on.
type bundleKey struct {
	packID, version, checksum, agentType, activeKey string
	keys                                            int // they are only added
	day                                             time.Time
}

func NewBundles(db *gorm.DB) *Bundles {
	return &Bundles{db: db, now: time.Now, cached: map[bundleKey]*Signed{}}
}

// For returns the bundle of the policy in force for agentType in projectID,
// nil outside any project: without rules if none is assigned. An error means
// that there may be rules, and must never look like a bundle without any.
func (s *Bundles) For(agentType string, projectID *uint) (*Signed, error) {
	keys, err := Keys(s.db)
	if err != nil {
		return nil, err
	}
	key := bundleKey{agentType: agentType, activeKey: keys.Active.ID, keys: len(keys.All), day: issued(s.now())}
	a, err := models.ResolveAgentPolicy(s.db, agentType, projectID)
	assigned := !errors.Is(err, models.ErrAgentPolicyAssignmentNotFound)
	if err != nil && assigned {
		return nil, err
	}
	if assigned {
		key.packID, key.version, key.checksum = a.PackID, a.PackVersion, a.Checksum
	}
	s.mu.Lock()
	out := s.cached[key]
	s.mu.Unlock()
	if out != nil {
		return out, nil
	}
	policy := &agentpolicy.Policy{}
	if assigned {
		var v models.PolicyPackVersion
		if err := s.db.Where("pack_id = ? AND version = ?", a.PackID, a.PackVersion).Take(&v).Error; err != nil {
			return nil, fmt.Errorf("policy pack %q version %s: %w", a.PackID, a.PackVersion, err)
		}
		if policy, err = agentpolicy.Parse([]byte(v.Content)); err != nil {
			return nil, fmt.Errorf("policy pack %q version %s: %w", a.PackID, a.PackVersion, err)
		}
	}
	raw, err := sign(keys, key, policy)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	out = &Signed{Raw: raw, ETag: `"` + hex.EncodeToString(sum[:]) + `"`, PackID: key.packID, Version: key.version}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cached) >= maxCached {
		clear(s.cached)
	}
	s.cached[key] = out
	return out, nil
}

// issued is the start of now's day, in UTC, which a bundle says it is from.
// So replicas serve the same bytes, and a client that keeps asking gets a new
// bundle every day, long before the one it has expires.
func issued(now time.Time) time.Time { return now.UTC().Truncate(24 * time.Hour) }

func sign(keys *KeySet, key bundleKey, policy *agentpolicy.Policy) ([]byte, error) {
	b := toolrule.Bundle{PackID: key.packID, Version: key.version, Checksum: key.checksum, AgentType: key.agentType,
		IssuedAt: key.day, ExpiresAt: key.day.Add(toolrule.Lifetime), Keys: keys.Public, Rules: []toolrule.Rule{}}
	if policy.ToolRules != nil {
		if err := convert(policy.ToolRules.Rules, &b.Rules); err != nil {
			return nil, err
		}
	}
	if policy.MCP != nil {
		if err := convert(policy.MCP, &b.MCP); err != nil {
			return nil, err
		}
	}
	private, err := keys.Active.PrivateKey()
	if err != nil {
		return nil, err
	}
	return toolrule.Sign(b, keys.Active.ID, private)
}

// convert copies a part of a policy to its type in package toolrule, which has
// the same JSON.
func convert(from, to any) error {
	raw, err := json.Marshal(from)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, to)
}

// Seed returns the file that a machine pack of v installs for the hook
// (toolrule.Seed), nil if the policy has nothing for the hook to do.
func Seed(db *gorm.DB, studioURL, agentType string, v *models.PolicyPackVersion) ([]byte, error) {
	policy, err := agentpolicy.Parse([]byte(v.Content))
	if err != nil {
		return nil, err
	}
	if policy.ToolRules == nil && (policy.MCP == nil || policy.MCP.Mode != agentpolicy.ModeLogOnly) {
		return nil, nil
	}
	keys, err := Keys(db)
	if err != nil {
		return nil, err
	}
	raw, err := sign(keys, bundleKey{packID: v.PackID, version: v.Version, checksum: v.Checksum, agentType: agentType, day: issued(time.Now())}, policy)
	if err != nil {
		return nil, err
	}
	return json.Marshal(toolrule.Seed{Studio: studioURL, Keys: keys.Public, Bundle: raw})
}
