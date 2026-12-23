package analytics

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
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
	// agentTypesRefresh is how often the catalog's version rules are read.
	agentTypesRefresh = time.Minute
	// maxPendingAgentTypes bounds the sightings held between two writes.
	// Names come from request headers.
	maxPendingAgentTypes = 1000
	// maxSightingAge is how old a record can be for its time to count. Edges
	// hold back records for a day unless configured otherwise. It is well below
	// models.DiscoveredAgentTypeRetention, so that a type is not dropped for
	// an edge's wrong clock as soon as it is listed.
	maxSightingAge = 7 * 24 * time.Hour
	// agentTypesPurge is how often discovered types that are no longer seen are
	// removed.
	agentTypesPurge = time.Hour
	// fullLogInterval is how often a full list is logged, and how often
	// sightings there was no room for.
	fullLogInterval = time.Hour
)

var (
	// agentTypesFlush is how often what was seen is written to the catalog.
	agentTypesFlush = 10 * time.Second
	// agentTypesRetry is when the version rules are read again after a failure.
	agentTypesRetry = 5 * time.Second
	// agentTypesDBTime is how long one read or write of the catalog may take,
	// waiting for locks included.
	agentTypesDBTime = time.Second
)

// agentTypes keeps the agent type catalog up to date from the chat records:
// which types were seen, and which clients no type is known for. It also
// flags records whose agent version the catalog does not accept. All of it is
// information; nothing is blocked. The counts are approximate: what is noted
// while the process ends can be lost.
//
// Recording never waits for the catalog: flag and note use only what is in
// memory. The handler's catalog goroutine (run) reads and writes the table,
// with statements that end after agentTypesDBTime and are not held while the
// database is away.
//
// A nil *agentTypes flags and notes nothing.
type agentTypes struct {
	db                   *gorm.DB      // not held
	every, retry, dbTime time.Duration // agentTypesFlush, agentTypesRetry and agentTypesDBTime

	// rules are the version rules last read, nil before the first time. They
	// stay in use when a later read fails. Until there are any, a record gets
	// no AgentVersionFlag, also not later, and a call that declares a built-in
	// or custom type does not count as a sighting of it.
	rules atomic.Pointer[map[string]agentVersionRule]

	mu      sync.Mutex // never held during a query
	pending map[agentTypeKey]*models.AgentTypeSighting
	dropped int64 // calls of names there was no room for in pending

	refreshFailed atomic.Bool // whether the last read of the rules failed

	// flush and purge only: whether the last write failed, when old discovered
	// types were last removed, and the last warnings about a full list and
	// about dropped calls.
	writeFailed               bool
	purged                    time.Time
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
	return &agentTypes{db: dbhold.Unheld(db), every: agentTypesFlush, retry: agentTypesRetry, dbTime: agentTypesDBTime,
		pending: map[agentTypeKey]*models.AgentTypeSighting{}}
}

// run reads the rules and writes what was seen until ctx is done. Then it
// writes once more, after the writer of the records has returned
// (recordsDone), or without it if that takes too long.
func (a *agentTypes) run(ctx context.Context, recordsDone <-chan struct{}) {
	flush := time.NewTicker(a.every)
	defer flush.Stop()
	next := func() time.Duration {
		if a.refreshFailed.Load() {
			return a.retry
		}
		return agentTypesRefresh
	}
	refresh := time.NewTimer(next())
	defer refresh.Stop()
	for ctx.Err() == nil {
		select {
		case <-refresh.C:
			a.refresh(ctx)
			refresh.Reset(next())
		case <-flush.C:
			a.flush(ctx)
			a.purge(ctx)
		case <-ctx.Done():
		}
	}
	select {
	case <-recordsDone:
	case <-time.After(a.dbTime):
	}
	a.flush(context.WithoutCancel(ctx))
}

// refresh reads the version rules. If that fails, the last ones stay.
func (a *agentTypes) refresh(ctx context.Context) {
	dbCtx, cancel := context.WithTimeout(ctx, a.dbTime)
	defer cancel()
	var rows []models.CatalogAgentType
	if err := a.db.WithContext(dbCtx).Select("id", "min_version", "blocked_versions").Find(&rows).Error; err != nil {
		if !a.refreshFailed.Swap(true) && ctx.Err() == nil { // once, not every agentTypesRetry
			logger.Warnf("Could not read the agent types; agent versions are flagged by the rules last read, if any: %s", sanitizeError(err))
		}
		return
	}
	a.refreshFailed.Store(false)
	rules := make(map[string]agentVersionRule, len(rows))
	for _, t := range rows {
		rules[t.ID] = agentVersionRule{min: t.MinVersion, blocked: t.BlockedVersions}
	}
	a.rules.Store(&rules)
}

// flag sets AgentVersionFlag on records, before they are written. A version
// that cannot be read is not flagged as too old.
func (a *agentTypes) flag(records ...*models.LLMChatRecord) {
	if a == nil {
		return
	}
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

// DeclaredAgentTypeID is the catalog id of an agent type id that a client
// declared. It may have '-' or '.', which catalog ids do not have: it belongs
// to the type it would be discovered as. It is "" for an id that names no type.
func DeclaredAgentTypeID(id string) string {
	if t, ok := authidentity.ParseAgentType(id); !ok || t.ID != id {
		return ""
	}
	return models.DiscoveredAgentTypeID(id)
}

// lookup finds the record's agent type in the catalog, a declared one also by
// its DeclaredAgentTypeID. The record keeps the id as it was sent. The id is
// "" for a declared one that a request's header could not have given: an
// edge's record was not checked as a header is.
func (a *agentTypes) lookup(rec *models.LLMChatRecord) (id string, rule agentVersionRule, listed bool) {
	id = rec.AgentTypeID
	declared := rec.AgentTypeSource == string(authidentity.AgentTypeDeclared)
	if declared && DeclaredAgentTypeID(id) == "" {
		return "", agentVersionRule{}, false
	}
	catalog := a.catalog()
	rule, listed = catalog[id]
	if !listed && declared {
		id = DeclaredAgentTypeID(id)
		rule, listed = catalog[id]
	}
	return id, rule, listed
}

// catalog is the version rule of every type in the catalog, as last read. The
// map is never changed.
func (a *agentTypes) catalog() map[string]agentVersionRule {
	if rules := a.rules.Load(); rules != nil {
		return *rules
	}
	return nil
}

// note remembers the agent types of stored records until the next write.
func (a *agentTypes) note(records ...*models.LLMChatRecord) {
	if a == nil {
		return
	}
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
		if s.ID == "" { // not a type's name, or one without a letter or digit
			continue
		}
		// Text from the client, by way of an edge: only a version is kept.
		if !agentident.ValidVersion(s.Version) {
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

// flush writes what was seen. What cannot be written in agentTypesDBTime is
// kept for the next time. On SQLite a wait for the lock can take longer.
func (a *agentTypes) flush(ctx context.Context) {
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
	dbCtx, cancel := context.WithTimeout(ctx, a.dbTime)
	defer cancel()
	notListed, unrecorded, err := models.RecordAgentTypeSightings(a.db.WithContext(dbCtx), sightings, time.Now().UTC())
	if err != nil {
		if !a.writeFailed && ctx.Err() == nil { // once, not every agentTypesFlush
			logger.Warnf("Seen agent types not written; they are kept in memory and tried again: %s", sanitizeError(err))
		}
		for _, s := range unrecorded {
			a.add(s)
		}
	}
	a.writeFailed = err != nil
	// Both can go on until someone acts; the metrics have every one.
	if n := len(notListed); n > 0 {
		metrics.RecordAgentTypesNotListed(ctx, n)
		if time.Since(a.fullLogged) >= fullLogInterval {
			a.fullLogged = time.Now()
			logger.Log.Warn().Strs("agent_types", notListed[:min(n, 20)]).Int("count", n).Int("limit", models.MaxDiscoveredAgentTypes).
				Msg("Unknown agent types seen but not listed: the list of discovered agent types is full")
		}
	}
	if dropped > 0 {
		metrics.RecordAgentTypeCallsDropped(ctx, dropped)
		if time.Since(a.droppedLogged) >= fullLogInterval {
			a.droppedLogged = time.Now()
			logger.Log.Warn().Int64("calls", dropped).Int("limit", maxPendingAgentTypes).
				Msg("Calls left out of the agent type catalog: too many different agent types since the last write")
		}
	}
}

// purge removes discovered types that were not seen for
// models.DiscoveredAgentTypeRetention, at most every agentTypesPurge. It goes
// after a flush that worked, so that a type just seen again stays.
func (a *agentTypes) purge(ctx context.Context) {
	if a.writeFailed || time.Since(a.purged) < agentTypesPurge {
		return
	}
	a.purged = time.Now()
	dbCtx, cancel := context.WithTimeout(ctx, a.dbTime)
	defer cancel()
	n, err := models.PurgeDiscoveredAgentTypes(a.db.WithContext(dbCtx), time.Now().UTC())
	if err != nil {
		if ctx.Err() == nil {
			logger.Warnf("Old discovered agent types not removed: %s", sanitizeError(err))
		}
	} else if n > 0 {
		logger.Infof("Removed %d discovered agent types that were no longer seen", n)
	}
}
