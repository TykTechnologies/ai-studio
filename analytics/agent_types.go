package analytics

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	// agentTypesTTL is how long the catalog's version rules are kept.
	agentTypesTTL = time.Minute
	// maxPendingAgentTypes bounds the sightings held between two writes.
	// Names come from request headers.
	maxPendingAgentTypes = 1000
	// maxSightingAge is how old a record can be for its time to count. Edges
	// hold back records for a day unless configured otherwise. It is well below
	// models.DiscoveredAgentTypeRetention, so that a type is not dropped for
	// an edge's wrong clock as soon as it is listed.
	maxSightingAge = 7 * 24 * time.Hour
	// agentTypesFlushTime is how long a write to the catalog may take, waiting
	// for locks included: the writer of the records does it.
	agentTypesFlushTime = time.Second
	// fullLogInterval is how often a full list is logged, and how often
	// sightings there was no room for.
	fullLogInterval = time.Hour
)

// agentTypesFlush is how often what was seen is written to the catalog.
var agentTypesFlush = 10 * time.Second

// agentTypes keeps the agent type catalog up to date from the chat records:
// which types were seen, and which clients no type is known for. It also
// flags records whose agent version the catalog does not accept. All of it is
// information; nothing is blocked. The counts are approximate: what was not
// yet written when the process ends is lost.
type agentTypes struct {
	db *gorm.DB

	loading sync.Mutex // held while rules are read; taken before mu

	mu       sync.Mutex // never held during a query
	rules    map[string]agentVersionRule
	loadedAt time.Time
	pending  map[agentTypeKey]*models.AgentTypeSighting
	dropped  int64 // calls of names there was no room for in pending

	// The last warnings about a full list and about dropped calls; flush only.
	fullLogged, droppedLogged time.Time
}

type agentVersionRule struct {
	min     string
	blocked []string
}

type agentTypeKey struct {
	id    string
	known bool
}

func newAgentTypes(db *gorm.DB) *agentTypes {
	return &agentTypes{db: db, pending: map[agentTypeKey]*models.AgentTypeSighting{}}
}

// flag sets AgentVersionFlag on records, before they are written. A version
// that cannot be read is not flagged as too old.
func (a *agentTypes) flag(records ...*models.LLMChatRecord) {
	for _, rec := range records {
		if rec == nil || judgeCall(rec) || rec.AgentTypeID == "" || rec.AgentTypeVersion == "" {
			continue
		}
		_, rule, ok := a.lookup(rec)
		if !ok {
			continue
		}
		if slices.Contains(rule.blocked, rec.AgentTypeVersion) {
			rec.AgentVersionFlag = models.AgentVersionBlocked
		} else if older, ok := agentident.OlderVersion(rec.AgentTypeVersion, rule.min); ok && older {
			rec.AgentVersionFlag = models.AgentVersionBelowMin
		}
	}
}

// judgeCall reports whether rec is a guardrail judge's call. It has the agent
// type of the request it judged, but the agent did not make it.
func judgeCall(rec *models.LLMChatRecord) bool {
	return rec.InteractionType == models.GuardrailJudgeInteraction
}

// lookup finds the record's agent type in the catalog. A client may declare
// an id with '-' or '.', which catalog ids do not have: it belongs to the type
// it would be discovered as. The record keeps the id as it was sent.
func (a *agentTypes) lookup(rec *models.LLMChatRecord) (id string, rule agentVersionRule, listed bool) {
	id, catalog := rec.AgentTypeID, a.catalog()
	rule, listed = catalog[id]
	if !listed && rec.AgentTypeSource == string(authidentity.AgentTypeDeclared) {
		id = models.DiscoveredAgentTypeID(id)
		rule, listed = catalog[id]
	}
	return id, rule, listed
}

// catalog is the version rule of every type in the catalog, at most
// agentTypesTTL old, or older while it is being read or cannot be. Only the
// first read is waited for. The map is never changed.
func (a *agentTypes) catalog() map[string]agentVersionRule {
	rules, fresh := a.cached()
	if fresh {
		return rules
	}
	if rules == nil {
		a.loading.Lock()
	} else if !a.loading.TryLock() {
		return rules
	}
	defer a.loading.Unlock()
	if rules, fresh = a.cached(); fresh { // read in the meantime
		return rules
	}
	var rows []models.CatalogAgentType
	err := a.db.Select("id", "min_version", "blocked_versions").Find(&rows).Error
	if err != nil {
		logger.Warnf("Could not read the agent types; agent versions may not be flagged: %s", sanitizeError(err))
	} else {
		rules = make(map[string]agentVersionRule, len(rows))
		for _, t := range rows {
			rules[t.ID] = agentVersionRule{min: t.MinVersion, blocked: t.BlockedVersions}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rules, a.loadedAt = rules, time.Now() // after an error too: not tried for every record
	return rules
}

// cached is what catalog last read; fresh is false when it is to be read
// again.
func (a *agentTypes) cached() (rules map[string]agentVersionRule, fresh bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rules, !a.loadedAt.IsZero() && time.Since(a.loadedAt) < agentTypesTTL
}

// note remembers the agent types of stored records until the next write.
func (a *agentTypes) note(records ...*models.LLMChatRecord) {
	now := time.Now().UTC()
	for _, rec := range records {
		if rec == nil || judgeCall(rec) {
			continue
		}
		at := rec.TimeStamp.UTC()
		// An edge's clock, or no time at all, which arrives as 1970.
		if at.After(now) || at.Before(now.Add(-maxSightingAge)) {
			at = now
		}
		s := models.AgentTypeSighting{Requests: 1, FirstSeen: at, LastSeen: at}
		switch {
		case rec.AgentTypeID != "":
			s.ID, s.Known, s.Version = rec.AgentTypeID, true, rec.AgentTypeVersion
			// Only a declared id can be one nobody set up. A registry or
			// token id is the administrator's.
			if rec.AgentTypeSource == string(authidentity.AgentTypeDeclared) {
				// It becomes a name in the catalog. An edge's record was not
				// checked as a request's header is.
				if t, ok := authidentity.ParseAgentType(rec.AgentTypeID); !ok || t.ID != rec.AgentTypeID {
					continue
				}
				s.ID, _, s.Known = a.lookup(rec)
				s.Name = rec.AgentTypeID
			}
		case rec.Client != "":
			c, ok := agentident.ParseClient(rec.Client)
			if !ok {
				continue
			}
			s.ID, s.Name, s.Version = models.DiscoveredAgentTypeID(c.Product), c.Product, c.Version
		default:
			continue
		}
		// Text from the client, by way of an edge: only a version is kept.
		if len(s.Version) > 64 || !agentident.ValidVersion(s.Version) {
			s.Version = ""
		}
		a.add(s)
	}
}

func (a *agentTypes) add(s models.AgentTypeSighting) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := agentTypeKey{s.ID, s.Known}
	p := a.pending[key]
	if p == nil {
		if len(a.pending) >= maxPendingAgentTypes {
			a.dropped += s.Requests
			return
		}
		a.pending[key] = &s
		return
	}
	p.Add(s)
}

// flush writes what was seen. What cannot be written in agentTypesFlushTime is
// kept for the next time. On SQLite a wait for the lock can take longer, but
// there the records wait for the same lock.
func (a *agentTypes) flush(h *DatabaseHandler) {
	a.mu.Lock()
	pending, dropped := a.pending, a.dropped
	a.pending, a.dropped = map[agentTypeKey]*models.AgentTypeSighting{}, 0
	a.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	sightings := make([]models.AgentTypeSighting, 0, len(pending))
	for _, s := range pending {
		sightings = append(sightings, *s)
	}
	ctx, cancel := context.WithTimeout(h.ctx, agentTypesFlushTime)
	defer cancel()
	// Not held while the database is away: it is tried again anyway.
	notListed, unrecorded, err := models.RecordAgentTypeSightings(dbhold.Unheld(a.db).WithContext(ctx), sightings, time.Now().UTC())
	if err != nil {
		if h.ctx.Err() == nil {
			logger.Warnf("Seen agent types not written, trying again in %s: %s", agentTypesFlush, sanitizeError(err))
		}
		for _, s := range unrecorded {
			a.add(s)
		}
	}
	// Both can go on until someone acts; the metrics have every one.
	if n := len(notListed); n > 0 {
		metrics.RecordAgentTypesNotListed(h.ctx, n)
		if time.Since(a.fullLogged) >= fullLogInterval {
			a.fullLogged = time.Now()
			logger.Log.Warn().Strs("agent_types", notListed[:min(n, 20)]).Int("count", n).Int("limit", models.MaxDiscoveredAgentTypes).
				Msg("Unknown agent types seen but not listed: the list of discovered agent types is full")
		}
	}
	if dropped > 0 {
		metrics.RecordAgentTypeCallsDropped(h.ctx, dropped)
		if time.Since(a.droppedLogged) >= fullLogInterval {
			a.droppedLogged = time.Now()
			logger.Log.Warn().Int64("calls", dropped).Int("limit", maxPendingAgentTypes).
				Msg("Calls left out of the agent type catalog: too many different agent types since the last write")
		}
	}
}
