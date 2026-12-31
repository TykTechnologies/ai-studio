package services

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
	"github.com/rs/zerolog/log"
)

const (
	// A session's count is kept for sessionIdle after its last request, the
	// refused ones included.
	sessionIdle = 24 * time.Hour
	// sessionTouchEvery is how often a session that spends nothing is stored as
	// in use. Its row can be that much older than its last request, so both
	// counts are kept that much longer.
	sessionTouchEvery   = time.Hour
	sessionCleanupEvery = time.Hour
	sessionRetryEvery   = 5 * time.Second
	// sessionSpendBatch bounds one multi-row INSERT (SQLite allows 999
	// variables; a row binds 7).
	sessionSpendBatch = 140
	// maxSessionLevels is how many sessions a request can count towards, its own
	// included.
	maxSessionLevels = 16
)

// SessionSpends counts what coding sessions spend, for their caps (Enterprise,
// models.SessionCap), while there are any. The analytics writer stores the
// counts, so that a restarted gateway counts on.
//
// Each gateway counts its own requests. Those that share a database add their
// spend to the same row and take over its total when they do: each then lets
// through what the others spent since its own last write.
//
// A session counts towards those above it from the first request that names one. What
// it spent before does not.
//
// The number of sessions has no bound of its own: each needs a priced request, and
// is forgotten a day after its last one.
type SessionSpends struct {
	mu      sync.Mutex
	entries map[sessionKey]*sessionSpend
	// unsaved are the entries to store.
	unsaved map[sessionKey]struct{}
	now     func() time.Time

	// storing is held while store runs: two gateways in one process, as in tests,
	// share the counts. The rest is for it only.
	storing              sync.Mutex
	retryAt, nextCleanup time.Time
	failing              bool
}

type sessionKey struct {
	app, user uint
	id        string
}

func (k sessionKey) compare(o sessionKey) int {
	return cmp.Or(cmp.Compare(k.app, o.app), cmp.Compare(k.user, o.user), cmp.Compare(k.id, o.id))
}

type sessionSpend struct {
	// parent is the session that started this one, "" for none that is known.
	// agentType is its own. Both are the first that it spent with.
	parent, agentType string
	// autonomy is how the agent said it runs with the session's latest request that
	// says so. It is not stored: after a restart, the caps for a class count again for
	// a session above another once it sends a request itself.
	autonomy string

	spent    float64 // of the sessions below it too, and pending included
	pending  float64 // not stored yet
	last     time.Time
	storedAt time.Time // last, as it is stored
}

// edgeSessionSpends is shared by the budget sync handler, the budget service
// and the analytics writer, like edgeIdentityBudgets.
var edgeSessionSpends = NewSessionSpends()

// NewSessionSpends returns an empty set.
func NewSessionSpends() *SessionSpends {
	return &SessionSpends{entries: map[sessionKey]*sessionSpend{}, unsaved: map[sessionKey]struct{}{},
		now: func() time.Time { return time.Now().UTC() }} // SQLite compares times as text
}

func ownKey(of budget.Session) sessionKey {
	return sessionKey{of.AppID, of.UserID, models.BoundTraceIdentity(of.ID)}
}

// chain returns the session and those above it, up to the outermost one that is
// known, but at most one more than maxSessionLevels: a client that names its parents
// from the innermost session outwards can link any number of them. A client names only
// the session one level up. s.mu is held.
func (s *SessionSpends) chain(of budget.Session) []sessionKey {
	k, parent := ownKey(of), models.BoundTraceIdentity(of.ParentID)
	var out []sessionKey
	for len(out) <= maxSessionLevels && !slices.Contains(out, k) { // the client can name them in a circle
		out = append(out, k)
		if e := s.entries[k]; e != nil && e.parent != "" {
			parent = e.parent
		}
		if parent == "" {
			break
		}
		k.id, parent = parent, ""
	}
	return out
}

// Reached reports whether the session or one above it has spent a cap of its own.
// Each counts with its own agent type and autonomy class; the project is that of
// their App. All of them are in use then.
func (s *SessionSpends) Reached(of budget.Session, caps sessionCaps) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, reached := s.now(), false
	for i, k := range s.chain(of) {
		e := s.entries[k]
		if e == nil {
			continue
		}
		e.last = now
		if now.Sub(e.storedAt) >= sessionTouchEvery {
			s.unsaved[k] = struct{}{}
		}
		types := []string{e.agentType}
		if i == 0 {
			types = append(types, of.AgentType)
			e.autonomy = cmp.Or(of.Autonomy, e.autonomy)
		}
		of.Autonomy = e.autonomy
		for _, of.AgentType = range types {
			limit, ok := caps.lowest(of)
			reached = reached || ok && e.spent >= limit
		}
	}
	return reached
}

// Record adds a request's cost to its session and to those above it.
func (s *SessionSpends) Record(of budget.Session, amount float64) {
	if of.UserID == 0 || of.ID == "" || !(amount > 0) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now, chain := s.now(), s.chain(of)
	if len(chain) > maxSessionLevels {
		// The session above it is left out, so that the outermost one still counts.
		chain = slices.Delete(chain, 1, 2)
	}
	for i, k := range chain {
		e := s.entries[k]
		if e == nil {
			e = &sessionSpend{}
			s.entries[k] = e
		}
		if i == 0 {
			e.agentType = cmp.Or(e.agentType, models.DiscoveredAgentTypeID(of.AgentType))
			e.autonomy = cmp.Or(of.Autonomy, e.autonomy)
			if len(chain) > 1 {
				e.parent = cmp.Or(e.parent, chain[1].id)
			}
		}
		e.spent += amount
		e.pending += amount
		e.last = now
		s.unsaved[k] = struct{}{}
	}
}

// load takes the stored counts, at a start.
func (s *SessionSpends) load(db *gorm.DB) error {
	var rows []database.SessionSpend
	if err := db.Where("updated_at >= ?", s.cutoff()).Find(&rows).Error; err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range rows {
		k := sessionKey{r.AppID, r.UserID, r.SessionID}
		e := s.entries[k]
		if e == nil {
			e = &sessionSpend{last: r.UpdatedAt}
			s.entries[k] = e
		}
		e.parent, e.agentType = cmp.Or(e.parent, r.ParentID), cmp.Or(e.agentType, r.AgentType)
		e.storedAt = r.UpdatedAt
		e.spent = max(e.spent, r.Spent+e.pending)
	}
	return nil
}

// cutoff is before when an unused session is forgotten.
func (s *SessionSpends) cutoff() time.Time {
	return s.now().Add(-sessionIdle - sessionTouchEvery)
}

// store writes what changed, and removes the counts of idle sessions from time
// to time. What cannot be written still counts here and is tried again. Only
// the analytics writer calls it.
func (s *SessionSpends) store(run func(func(tx *gorm.DB) error) error, last bool) {
	s.storing.Lock()
	defer s.storing.Unlock()
	now := s.now()
	if now.Before(s.retryAt) && !last {
		return
	}
	err := s.write(run)
	if err == nil && !now.Before(s.nextCleanup) {
		s.nextCleanup = now.Add(sessionCleanupEvery)
		err = s.cleanup(run)
	}
	if err == nil {
		s.failing = false
		return
	}
	s.retryAt = now.Add(sessionRetryEvery)
	if !s.failing && !database.IsStorageFull(err) {
		log.Error().Err(err).Msg("Failed to store the spend of coding sessions; trying again. It counts here meanwhile")
	}
	s.failing = true
}

func (s *SessionSpends) write(run func(func(tx *gorm.DB) error) error) error {
	rows := s.take()
	if len(rows) == 0 {
		return nil
	}
	// The rows are in the order of their keys, so gateways that share a
	// database do not wait for each other in a circle.
	var stored []database.SessionSpend
	err := run(func(tx *gorm.DB) error {
		stored = slices.Clone(rows) // the insert fills in the totals
		for batch := range slices.Chunk(stored, sessionSpendBatch) {
			if err := tx.Clauses(clause.OnConflict{
				Columns: []clause.Column{{Name: "app_id"}, {Name: "user_id"}, {Name: "session_id"}},
				DoUpdates: clause.Assignments(map[string]any{
					"parent_id":  gorm.Expr("CASE WHEN session_spends.parent_id = '' THEN excluded.parent_id ELSE session_spends.parent_id END"),
					"agent_type": gorm.Expr("CASE WHEN session_spends.agent_type = '' THEN excluded.agent_type ELSE session_spends.agent_type END"),
					"spent":      gorm.Expr("session_spends.spent + excluded.spent"),
					"updated_at": gorm.Expr("excluded.updated_at"),
				}),
			}, clause.Returning{}).Create(&batch).Error; err != nil {
				return err
			}
		}
		return nil
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		for _, r := range rows {
			k := sessionKey{r.AppID, r.UserID, r.SessionID}
			if e := s.entries[k]; e != nil {
				e.pending += r.Spent
				s.unsaved[k] = struct{}{}
			}
		}
		return err
	}
	for _, r := range stored {
		if e := s.entries[sessionKey{r.AppID, r.UserID, r.SessionID}]; e != nil {
			e.spent = max(e.spent, r.Spent+e.pending)
		}
	}
	return nil
}

// take returns the spend and use to store, and marks them stored.
func (s *SessionSpends) take() []database.SessionSpend {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := make([]database.SessionSpend, 0, len(s.unsaved))
	for k := range s.unsaved {
		if e := s.entries[k]; e != nil {
			rows = append(rows, database.SessionSpend{AppID: k.app, UserID: k.user, SessionID: k.id, ParentID: e.parent, AgentType: e.agentType, Spent: e.pending, UpdatedAt: e.last})
			e.pending, e.storedAt = 0, e.last
		}
	}
	clear(s.unsaved)
	slices.SortFunc(rows, func(a, b database.SessionSpend) int {
		return sessionKey{a.AppID, a.UserID, a.SessionID}.compare(sessionKey{b.AppID, b.UserID, b.SessionID})
	})
	return rows
}

func (s *SessionSpends) cleanup(run func(func(tx *gorm.DB) error) error) error {
	cutoff := s.cutoff()
	if err := run(func(tx *gorm.DB) error {
		return tx.Where("updated_at < ?", cutoff).Delete(&database.SessionSpend{}).Error
	}); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.entries, func(_ sessionKey, e *sessionSpend) bool { return e.last.Before(cutoff) })
	return nil
}

// errSessionCap names neither the session nor the amount.
var errSessionCap = errors.New("budget exceeded: session spend cap exceeded")

// sessionCapKey is the project or agent type a cap is for, and the autonomy class,
// "" for every session.
type sessionCapKey struct{ scope, id, class string }

// sessionCaps are the caps by what they are for.
type sessionCaps map[sessionCapKey]float64

func newSessionCaps(all, byClass []budget.SessionCapData) sessionCaps {
	caps := make(sessionCaps, len(all)+len(byClass))
	for _, c := range all {
		caps[sessionCapKey{c.Scope, c.ScopeID, c.AutonomyClass}] = c.Amount
	}
	for _, c := range byClass {
		if c.AutonomyClass != "" { // never one for every session
			caps[sessionCapKey{c.Scope, c.ScopeID, c.AutonomyClass}] = c.Amount
		}
	}
	return caps
}

// lowest returns the lowest one of the caps of a session's project and agent type,
// for every session and for its autonomy class. The client names the class, so it only
// ever adds caps to those for every session.
func (c sessionCaps) lowest(of budget.Session) (amount float64, ok bool) {
	if len(c) == 0 {
		return 0, false
	}
	classes := []string{"", of.Autonomy}
	if of.Autonomy == "" {
		classes = classes[:1]
	}
	add := func(scope, id string) {
		for _, class := range classes {
			if v, has := c[sessionCapKey{scope, id, class}]; has && (!ok || v < amount) {
				amount, ok = v, true
			}
		}
	}
	if of.ProjectID != 0 {
		add(models.SessionCapProject, strconv.FormatUint(uint64(of.ProjectID), 10))
	}
	if of.AgentType != "" {
		// A client may declare acme-bot for the catalog's acme_bot.
		add(models.SessionCapAgentType, models.DiscoveredAgentTypeID(of.AgentType))
	}
	return amount, ok
}
