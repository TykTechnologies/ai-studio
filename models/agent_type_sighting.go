package models

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

const (
	// MaxCustomAgentTypes bounds the custom agent types.
	MaxCustomAgentTypes = agentident.MaxCustomAgents
	// MaxDiscoveredAgentTypes bounds the discovered agent types: their names
	// come from request headers, so anyone with a key can make them up.
	// Built-in and custom types do not count and never make room.
	MaxDiscoveredAgentTypes = 200
	// DiscoveredAgentTypeRetention is how long a discovered agent type that
	// is not seen stays listed.
	DiscoveredAgentTypeRetention = 30 * 24 * time.Hour
)

// AgentTypeSighting is what was seen of one agent type since the last time
// it was recorded.
type AgentTypeSighting struct {
	ID string
	// Known is set for the id of a catalog type. Otherwise the id was made
	// from a name in a request header (DiscoveredAgentTypeID) and may only
	// touch, or become, a discovered type.
	Known     bool
	Name      string // of a new discovered type
	Version   string // of the latest call that gave one, "" for none
	Requests  int64
	FirstSeen time.Time
	LastSeen  time.Time
}

// DiscoveredAgentTypeID is the catalog id for a name seen in traffic: lower
// case, with '_' for every other character than a letter or digit, none of them
// at either end, and at most 64 characters. An admin can use the id as it is.
// It is "" for a name without a letter or digit.
func DiscoveredAgentTypeID(name string) string {
	id := []byte(strings.ToLower(name))
	for i, b := range id {
		if (b < 'a' || b > 'z') && (b < '0' || b > '9') {
			id[i] = '_'
		}
	}
	id = bytes.Trim(id, "_")
	return string(bytes.TrimRight(id[:min(len(id), 64)], "_"))
}

// DeclaredAgentTypeID is the catalog id of an agent type id that a client
// declared. It may have '-' or '.', which catalog ids do not have: it belongs
// to the type it would be discovered as. It is "" for an id that names no type.
func DeclaredAgentTypeID(id string) string {
	if t, ok := authidentity.ParseAgentType(id); !ok || t.ID != id {
		return ""
	}
	return DiscoveredAgentTypeID(id)
}

// Add adds a later or earlier sighting of the same type to s.
func (s *AgentTypeSighting) Add(o AgentTypeSighting) {
	s.Requests += o.Requests
	if o.FirstSeen.Before(s.FirstSeen) {
		s.FirstSeen = o.FirstSeen
	}
	if !o.LastSeen.Before(s.LastSeen) {
		s.LastSeen = o.LastSeen
		if o.Version != "" {
			s.Version = o.Version
		}
	}
}

// RecordAgentTypeSightings adds sightings to the catalog. A name that is not
// listed becomes a discovered type; when the list is full, those not seen for
// DiscoveredAgentTypeRetention make room, and what still does not fit is
// returned as notListed. It leaves updated_at alone, which is when an admin
// changed the type.
//
// The names come from clients. However many there are, the number of
// statements is fixed, and their size depends on the size of the catalog.
//
// On an error, unrecorded is what was not written and can be tried again.
func RecordAgentTypeSightings(db *gorm.DB, sightings []AgentTypeSighting, now time.Time) (notListed []string, unrecorded []AgentTypeSighting, err error) {
	var missing []AgentTypeSighting
	err = db.Transaction(func(tx *gorm.DB) (err error) {
		missing, _, err = countAgentTypes(tx, sightings)
		return err
	})
	if err != nil {
		return nil, sightings, fmt.Errorf("recording seen agent types: %w", err)
	}
	if len(missing) == 0 {
		return nil, nil, nil
	}
	err = db.Transaction(func(tx *gorm.DB) (err error) {
		notListed, err = discoverAgentTypes(tx, missing, now)
		return err
	})
	if err != nil {
		return nil, missing, fmt.Errorf("recording discovered agent types: %w", err)
	}
	return notListed, nil, nil
}

// addSighting adds the sighting in a proposed row to the stored one. Records
// can arrive late: the latest call decides on the version.
var addSighting = clause.OnConflict{
	Columns: []clause.Column{{Name: "id"}},
	DoUpdates: clause.Assignments(map[string]any{
		"request_count": gorm.Expr("agent_types.request_count + excluded.request_count"),
		"first_seen_at": gorm.Expr("CASE WHEN agent_types.first_seen_at IS NULL OR agent_types.first_seen_at > excluded.first_seen_at" +
			" THEN excluded.first_seen_at ELSE agent_types.first_seen_at END"),
		"last_seen_at": gorm.Expr("CASE WHEN agent_types.last_seen_at IS NULL OR agent_types.last_seen_at < excluded.last_seen_at" +
			" THEN excluded.last_seen_at ELSE agent_types.last_seen_at END"),
		"last_seen_version": gorm.Expr("CASE WHEN excluded.last_seen_version <> '' AND (agent_types.last_seen_at IS NULL OR agent_types.last_seen_at <= excluded.last_seen_at)" +
			" THEN excluded.last_seen_version ELSE agent_types.last_seen_version END"),
	}),
}

// countAgentTypes adds the sightings of listed types to their rows. It returns
// the names that could be discovered, and how many discovered types there are.
func countAgentTypes(tx *gorm.DB, sightings []AgentTypeSighting) (missing []AgentTypeSighting, discovered int, err error) {
	var catalog []CatalogAgentType
	if err := tx.Select("id", "status").Find(&catalog).Error; err != nil {
		return nil, 0, err
	}
	status := make(map[string]AgentTypeStatus, len(catalog))
	for _, t := range catalog {
		status[t.ID] = t.Status
		if t.Status == AgentTypeStatusDiscovered {
			discovered++
		}
	}
	// A name in a header is no proof of a built-in or custom type.
	counts := func(s AgentTypeSighting, st AgentTypeStatus) bool { return s.Known || st == AgentTypeStatusDiscovered }
	seen := map[string][]AgentTypeSighting{} // known, and by its name
	for _, s := range sightings {
		if st, listed := status[s.ID]; !listed {
			if !s.Known { // else it is gone
				missing = append(missing, s)
			}
		} else if counts(s, st) {
			seen[s.ID] = append(seen[s.ID], s)
		}
	}
	if len(seen) == 0 {
		return missing, discovered, nil
	}

	// The rows are locked in id order, so that replicas do not deadlock, and so
	// that the upsert does not bring back one that was just deleted.
	ids := slices.Sorted(maps.Keys(seen))
	lock := tx
	if tx.Dialector.Name() == "postgres" {
		lock = tx.Clauses(clause.Locking{Strength: "NO KEY UPDATE"})
	}
	var rows []CatalogAgentType
	if err := lock.Select("id", "kind", "name", "status").Where("id IN ?", ids).Order("id").Find(&rows).Error; err != nil {
		return missing, discovered, err
	}
	// The status as it is now: an admin may just have made a type custom.
	write := rows[:0]
	for _, t := range rows {
		var sum *AgentTypeSighting
		for _, s := range seen[t.ID] {
			if !counts(s, t.Status) {
				continue
			}
			if sum == nil {
				sum = &s
			} else {
				sum.Add(s)
			}
		}
		if sum != nil {
			t.setSighting(*sum)
			write = append(write, t)
		}
	}
	if len(write) == 0 {
		return missing, discovered, nil
	}
	return missing, discovered, tx.Clauses(addSighting).Create(&write).Error
}

func (t *CatalogAgentType) setSighting(s AgentTypeSighting) {
	t.FirstSeenAt, t.LastSeenAt = &s.FirstSeen, &s.LastSeen
	t.LastSeenVersion, t.RequestCount = clampString(s.Version, 64), s.Requests
}

// discoverAgentTypes adds the missing ones to the discovered types, as far as
// there is room. One replica at a time does this, so the limit holds.
func discoverAgentTypes(tx *gorm.DB, missing []AgentTypeSighting, now time.Time) (notListed []string, err error) {
	if tx.Dialector.Name() == "postgres" {
		h := fnv.New64a()
		_, _ = h.Write([]byte("agent-types-discovered"))
		if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", int64(h.Sum64())).Error; err != nil {
			return nil, err
		}
	}
	// Another replica may have listed some just now.
	fresh, discovered, err := countAgentTypes(tx, missing)
	if err != nil || len(fresh) == 0 {
		return nil, err
	}
	room := max(MaxDiscoveredAgentTypes-discovered, 0)
	if room < len(fresh) {
		freed, err := dropStaleAgentTypes(tx, len(fresh)-room, now.Add(-DiscoveredAgentTypeRetention))
		if err != nil {
			return nil, err
		}
		room += freed
	}
	slices.SortFunc(fresh, func(a, b AgentTypeSighting) int { return strings.Compare(a.ID, b.ID) })
	room = min(room, len(fresh))
	for _, s := range fresh[room:] {
		notListed = append(notListed, s.ID)
	}
	if room == 0 {
		return notListed, nil
	}
	rows := make([]CatalogAgentType, room)
	for i, s := range fresh[:room] {
		rows[i] = CatalogAgentType{ID: s.ID, Kind: AgentTypeKindCodingAgent, Name: clampString(s.Name, 255), Status: AgentTypeStatusDiscovered}
		rows[i].setSighting(s)
	}
	// An admin may be adding the same id.
	return notListed, tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error
}

// PurgeDiscoveredAgentTypes deletes the discovered types that were not seen for
// DiscoveredAgentTypeRetention, and returns how many. One with a policy pack or a
// session cap stays.
func PurgeDiscoveredAgentTypes(db *gorm.DB, now time.Time) (n int, err error) {
	err = db.Transaction(func(tx *gorm.DB) (err error) {
		n, err = dropStaleAgentTypes(tx, -1, now.Add(-DiscoveredAgentTypeRetention))
		return err
	})
	return n, err
}

// dropStaleAgentTypes deletes up to n discovered types (-1: all) last seen
// before cutoff, the longest unseen first. One with a policy pack or a session cap
// stays.
func dropStaleAgentTypes(tx *gorm.DB, n int, cutoff time.Time) (int, error) {
	stale := func() *gorm.DB {
		return tx.Where("status = ? AND last_seen_at < ?", AgentTypeStatusDiscovered, cutoff).
			Where("id NOT IN (SELECT agent_type FROM agent_policy_assignments)").
			Where("id NOT IN (SELECT agent_type FROM agent_policy_group_assignments)").
			Where("id NOT IN (SELECT scope_id FROM session_caps WHERE scope = ?)", SessionCapAgentType)
	}
	// The rows are locked before the DELETE looks at the assignments again: one
	// made in the meantime (PolicyPackService.Assign locks the type) then
	// counts. A row someone holds is not waited for.
	pick := stale()
	if tx.Dialector.Name() == "postgres" {
		pick = pick.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"})
	}
	var ids []string
	if err := pick.Model(&CatalogAgentType{}).Order("last_seen_at, id").Limit(n).Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
		return 0, err
	}
	res := stale().Where("id IN ?", ids).Delete(&CatalogAgentType{})
	return int(res.RowsAffected), res.Error
}
