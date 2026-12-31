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
	// variables; a row binds 5).
	sessionSpendBatch = 150
)

// SessionSpends counts what coding sessions spend, for their caps (Enterprise,
// models.SessionCap), while there are any. The analytics writer stores the
// counts, so that a restarted gateway counts on.
//
// Each gateway counts its own requests. Those that share a database add their
// spend to the same row and take over its total when they do: each then lets
// through what the others spent since its own last write.
//
// The number of sessions has no bound of its own: each needs a priced request, and
// is forgotten a day after its last one.
type SessionSpends struct {
	mu      sync.Mutex
	entries map[sessionKey]*sessionSpend
	// unsaved are the entries to store.
	unsaved map[sessionKey]struct{}
	// parents are the sessions that spent as part of another one, and the
	// outermost one known then. A client names only the session one level up.
	// A restart forgets them: a session two levels down then counts towards the
	// one above it until that one spends again.
	parents map[sessionKey]*sessionParent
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
	spent    float64 // pending included
	pending  float64 // not stored yet
	last     time.Time
	storedAt time.Time // last, as it is stored
}

type sessionParent struct {
	id   string
	last time.Time
}

// edgeSessionSpends is shared by the budget sync handler, the budget service
// and the analytics writer, like edgeIdentityBudgets.
var edgeSessionSpends = NewSessionSpends()

// NewSessionSpends returns an empty set.
func NewSessionSpends() *SessionSpends {
	return &SessionSpends{entries: map[sessionKey]*sessionSpend{}, unsaved: map[sessionKey]struct{}{}, parents: map[sessionKey]*sessionParent{},
		now: func() time.Time { return time.Now().UTC() }} // SQLite compares times as text
}

// key returns the key of a session and that of the outermost session it is known
// to be part of. s.mu is held.
func (s *SessionSpends) key(of budget.Session) (own, root sessionKey) {
	own = sessionKey{of.AppID, of.UserID, models.BoundTraceIdentity(of.ID)}
	root = own
	if of.ParentID != "" {
		root.id = models.BoundTraceIdentity(of.ParentID)
	}
	first, now := root, s.now()
	if p := s.parents[own]; p != nil {
		p.last = now // in use, though it may spend nothing itself
	}
	for p := s.parents[root]; p != nil; p = s.parents[root] {
		root.id = p.id
		p.last = now
	}
	if p := s.parents[first]; p != nil {
		p.id = root.id // the next walk is short
	}
	return own, root
}

// Spent returns what the session has spent.
func (s *SessionSpends) Spent(of budget.Session) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, root := s.key(of)
	e := s.entries[root]
	if e == nil {
		return 0
	}
	e.last = s.now()
	if e.last.Sub(e.storedAt) >= sessionTouchEvery {
		s.unsaved[root] = struct{}{}
	}
	return e.spent
}

// Record adds a request's cost to its session.
func (s *SessionSpends) Record(of budget.Session, amount float64) {
	if of.UserID == 0 || of.ID == "" || !(amount > 0) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	own, root := s.key(of)
	if s.parents[own] == nil && own != root {
		// root has no parent, so this makes no circle.
		s.parents[own] = &sessionParent{id: root.id, last: now}
	}
	e := s.entries[root]
	if e == nil {
		e = &sessionSpend{}
		s.entries[root] = e
	}
	e.spent += amount
	e.pending += amount
	e.last = now
	s.unsaved[root] = struct{}{}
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
			rows = append(rows, database.SessionSpend{AppID: k.app, UserID: k.user, SessionID: k.id, Spent: e.pending, UpdatedAt: e.last})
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
	maps.DeleteFunc(s.parents, func(_ sessionKey, p *sessionParent) bool { return p.last.Before(cutoff) })
	return nil
}

// errSessionCap names neither the session nor the amount.
var errSessionCap = errors.New("budget exceeded: session spend cap exceeded")

// sessionCapKey is the project or agent type a cap is for.
type sessionCapKey struct{ scope, id string }

// sessionCaps are the caps by what they are for.
type sessionCaps map[sessionCapKey]float64

func newSessionCaps(list []budget.SessionCapData) sessionCaps {
	caps := make(sessionCaps, len(list))
	for _, c := range list {
		caps[sessionCapKey{c.Scope, c.ScopeID}] = c.Amount
	}
	return caps
}

// lowest returns the lower one of the caps of a session's project and agent
// type.
func (c sessionCaps) lowest(of budget.Session) (amount float64, ok bool) {
	if len(c) == 0 {
		return 0, false
	}
	add := func(scope, id string) {
		if v, has := c[sessionCapKey{scope, id}]; has && (!ok || v < amount) {
			amount, ok = v, true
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
