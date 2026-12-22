package models

import (
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

const (
	// MaxCustomAgentTypes bounds the custom agent types.
	MaxCustomAgentTypes = 100
	// MaxDiscoveredAgentTypes bounds the discovered agent types: their names
	// come from request headers, so anyone with a key can make them up.
	// Built-in and custom types do not count and never make room.
	MaxDiscoveredAgentTypes = 200
	// DiscoveredAgentTypeRetention is how long a discovered agent type that
	// is not seen keeps its place when a new one needs it.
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
// case, with '_' for every other character than a letter or digit, and at
// most 64 characters.
func DiscoveredAgentTypeID(name string) string {
	id := []byte(strings.ToLower(name[:min(len(name), 64)]))
	for i, b := range id {
		if (b < 'a' || b > 'z') && (b < '0' || b > '9') {
			id[i] = '_'
		}
	}
	return string(id)
}

// RecordAgentTypeSightings adds sightings to the catalog, in id order so that
// replicas do not deadlock. A name that is not listed becomes a discovered
// type; when the list is full, those not seen for
// DiscoveredAgentTypeRetention make room, and what still does not fit is
// returned as notListed. It leaves updated_at alone, which is when an admin
// changed the type.
//
// On an error, unrecorded is what was not written and can be tried again.
func RecordAgentTypeSightings(db *gorm.DB, sightings []AgentTypeSighting, now time.Time) (notListed []string, unrecorded []AgentTypeSighting, err error) {
	sightings = slices.Clone(sightings)
	slices.SortFunc(sightings, func(a, b AgentTypeSighting) int { return strings.Compare(a.ID, b.ID) })
	var missing []AgentTypeSighting
	err = db.Transaction(func(tx *gorm.DB) error {
		missing = missing[:0]
		for _, s := range sightings {
			found, err := touchAgentType(tx, s)
			if err != nil {
				return err
			}
			if !found && !s.Known {
				missing = append(missing, s)
			}
		}
		return nil
	})
	if err != nil {
		return nil, sightings, fmt.Errorf("recording seen agent types: %w", err)
	}
	if len(missing) == 0 {
		return nil, nil, nil
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		notListed, err = discoverAgentTypes(tx, missing, now)
		return err
	})
	if err != nil {
		return nil, missing, fmt.Errorf("recording discovered agent types: %w", err)
	}
	return notListed, nil, nil
}

// touchAgentType adds a sighting to its row; found is false when there is
// none.
func touchAgentType(tx *gorm.DB, s AgentTypeSighting) (found bool, err error) {
	set := map[string]any{
		"request_count": gorm.Expr("request_count + ?", s.Requests),
		"first_seen_at": gorm.Expr("CASE WHEN first_seen_at IS NULL OR first_seen_at > ? THEN ? ELSE first_seen_at END", s.FirstSeen, s.FirstSeen),
		"last_seen_at":  gorm.Expr("CASE WHEN last_seen_at IS NULL OR last_seen_at < ? THEN ? ELSE last_seen_at END", s.LastSeen, s.LastSeen),
	}
	if s.Version != "" {
		// Records can arrive late; the latest call decides.
		set["last_seen_version"] = gorm.Expr("CASE WHEN last_seen_at IS NULL OR last_seen_at <= ? THEN ? ELSE last_seen_version END", s.LastSeen, clampString(s.Version, 64))
	}
	q := tx.Model(&CatalogAgentType{}).Where("id = ?", s.ID)
	if !s.Known {
		// A name in a header is no proof of a built-in or custom type.
		q = q.Where("status = ?", AgentTypeStatusDiscovered)
	}
	res := q.UpdateColumns(set)
	return res.RowsAffected > 0, res.Error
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
	ids := make([]string, len(missing))
	for i, s := range missing {
		ids[i] = s.ID
	}
	var listed []CatalogAgentType
	if err := tx.Select("id", "status").Where("id IN ?", ids).Find(&listed).Error; err != nil {
		return nil, err
	}
	status := map[string]AgentTypeStatus{}
	for _, t := range listed {
		status[t.ID] = t.Status
	}
	var fresh []AgentTypeSighting
	for _, s := range missing {
		switch status[s.ID] {
		case "":
			fresh = append(fresh, s)
		case AgentTypeStatusDiscovered: // by another replica, just now
			if _, err := touchAgentType(tx, s); err != nil {
				return nil, err
			}
		}
	}
	if len(fresh) == 0 {
		return nil, nil
	}
	var n int64
	if err := tx.Model(&CatalogAgentType{}).Where("status = ?", AgentTypeStatusDiscovered).Count(&n).Error; err != nil {
		return nil, err
	}
	room := MaxDiscoveredAgentTypes - int(n)
	if room < len(fresh) {
		freed, err := dropStaleAgentTypes(tx, len(fresh)-room, now.Add(-DiscoveredAgentTypeRetention))
		if err != nil {
			return nil, err
		}
		room += freed
	}
	room = max(room, 0)
	for _, s := range fresh[min(room, len(fresh)):] {
		notListed = append(notListed, s.ID)
	}
	fresh = fresh[:min(room, len(fresh))]
	if len(fresh) == 0 {
		return notListed, nil
	}
	rows := make([]CatalogAgentType, len(fresh))
	for i, s := range fresh {
		rows[i] = CatalogAgentType{
			ID: s.ID, Kind: AgentTypeKindCodingAgent, Name: clampString(s.Name, 255), Status: AgentTypeStatusDiscovered,
			FirstSeenAt: &s.FirstSeen, LastSeenAt: &s.LastSeen, LastSeenVersion: clampString(s.Version, 64), RequestCount: s.Requests,
		}
	}
	// An admin may be adding the same id.
	return notListed, tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error
}

// dropStaleAgentTypes deletes up to n discovered types last seen before
// cutoff, the longest unseen first. One a policy pack is assigned to stays.
func dropStaleAgentTypes(tx *gorm.DB, n int, cutoff time.Time) (int, error) {
	stale := func() *gorm.DB {
		return tx.Where("status = ? AND last_seen_at < ?", AgentTypeStatusDiscovered, cutoff).
			Where("id NOT IN (?)", tx.Model(&AgentPolicyAssignment{}).Select("agent_type"))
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
