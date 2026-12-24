package services

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// TokenBindingStore is the edge's token binding table (TAS-51,
// pkg/tokenbinding): which issuer client authenticates as which App. The
// control plane sends it on its stream, in full or as deltas; each table
// applied is used at once, stored right after in the background
// (database.TokenBinding, hubLists), so that the control plane's next message
// does not wait for the disk, and loaded at start, so a restarted edge
// refuses a revoked client from its first request, before the control plane
// answers.
type TokenBindingStore struct {
	db *gorm.DB

	// applyMu serialises Apply; mu guards the table, held only to read it
	// or swap it, so lookups never wait on the database.
	applyMu sync.Mutex
	mu      sync.RWMutex
	table   tokenbinding.Table
	hash    string
	// version counts the tables applied, so an answer given under one can
	// tell any change since, even one back to the same table.
	version uint64
	// users is the token user links (token_user_links.go), under mu.
	users userLinks
	// usersSeq counts the changes of users. usersListSeq is the count at the
	// last whole list, and userSeq at each later ReplaceUser of a user: what
	// an answer that was asked for before is older than. All under mu.
	usersSeq, usersListSeq uint64
	userSeq                map[uint]uint64
	// agentApps is the bound Apps that are agents, as the last table said
	// (TokenBindingTable.agent_apps, whole on every message, which
	// replaces it). resolvedAgents is the agent Apps of clients the control
	// plane resolved (ProvisionTokenClientResponse.agent), until their
	// binding arrives. Both under mu.
	agentApps      map[uint32]bool
	resolvedAgents map[uint32]bool
	// spiffe is the live SPIFFE bindings (spiffe_bindings.go), under mu.
	spiffe spiffeBindings
	// lists stores the agent lists (agentState), the SPIFFE bindings and the
	// tables.
	lists *hubLists
	// stored is the table as this process last wrote or read it, nil when
	// that is not known (the rows are read then), and storedAgents the Apps
	// flagged in it; storedUsers is the same of users. Used only by storeTable
	// and storeUserLinks, whose calls lists makes one at a time.
	stored       tokenbinding.Table
	storedAgents map[uint32]bool
	storedUsers  *userLinks
	// checkTable and checkUsers: a full table came, so the next write goes by
	// the rows, which another process may have written (hub_lists.go).
	checkTable, checkUsers atomic.Bool

	// maxAge and confirmed: token_bindings_age.go. confirmedSaved is used
	// only by storeConfirmed, whose calls lists makes one at a time.
	maxAge         time.Duration
	confirmed      atomic.Int64
	confirmedSaved time.Time
}

// NewTokenBindingStore loads the stored table.
func NewTokenBindingStore(db *gorm.DB) (*TokenBindingStore, error) {
	return NewNamespaceTokenBindingStore(db, "")
}

// NewNamespaceTokenBindingStore is NewTokenBindingStore for an edge of a
// namespace: the control plane's lists stored for another one are not used.
func NewNamespaceTokenBindingStore(db *gorm.DB, namespace string) (*TokenBindingStore, error) {
	t, agents, err := loadBindingRows(db)
	if err != nil {
		return nil, err
	}
	users, err := loadUserLinks(db)
	if err != nil {
		return nil, err
	}
	known, err := loadAgentFlags(db)
	if err != nil {
		return nil, fmt.Errorf("load the agent Apps: %w", err)
	}
	for id := range agents {
		known = append(known, id)
	}
	noteKnownAgents(true, known...)
	lists := newHubLists(db, namespace)
	restoreAgents(lists)
	s := &TokenBindingStore{db: db, table: t, hash: t.Hash(), users: users, agentApps: agents, spiffe: loadSPIFFEBindings(lists), lists: lists, stored: t, storedAgents: agents, storedUsers: &users}
	if err := s.loadConfirmed(); err != nil {
		return nil, err
	}
	return s, nil
}

// Close stops the store's background writes, after a last one of what is
// not stored yet.
func (s *TokenBindingStore) Close() { s.lists.close() }

// AgentApp reports whether the App is known to be an agent from the
// binding table or a resolved client.
func (s *TokenBindingStore) AgentApp(appID uint32) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.agentApps[appID] || s.resolvedAgents[appID]
}

// noteAgentApp records that a client the control plane resolved is bound
// to an agent App, until its binding arrives with the table.
func (s *TokenBindingStore) noteAgentApp(appID uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resolvedAgents == nil {
		s.resolvedAgents = map[uint32]bool{}
	}
	s.resolvedAgents[appID] = true
	noteKnownAgents(false, appID)
}

// Hash is the hash of the table held.
func (s *TokenBindingStore) Hash() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.hash
}

// Version counts the tables applied; it changes with every Apply.
func (s *TokenBindingStore) Version() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.version
}

// ApplyAgentLists holds the agent lists sent with a table
// (grpc.AgentListsSink): the edge's agent registry, which is process-wide
// (installAgentLists), and which stored Apps are agents. They are in use when
// it returns, and stored in the background; the error is always nil.
func (s *TokenBindingStore) ApplyAgentLists(msg *pb.TokenBindingTable) error {
	installAgentLists(msg)
	if msg.AgentsSet {
		s.lists.storeAgentAppFlags()
	}
	return nil
}

// AgentsHash is the hash of the agent Apps held.
func (s *TokenBindingStore) AgentsHash() string { return AgentsHash() }

// AgentStatusHash is the hash of the suspended agent Apps held.
func (s *TokenBindingStore) AgentStatusHash() string { return AgentStatusHash() }

// Lookup returns the App a client is bound to, which may be switched off.
func (s *TokenBindingStore) Lookup(issuerID uint32, tenantID, clientID string) (b tokenbinding.Binding, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok = s.table[tokenbinding.Key{IssuerID: issuerID, TenantID: tenantID, ClientID: clientID}]
	return b, ok
}

// Apply applies a table or delta from the control plane and has the result
// stored in the background, when it is another one than before. A full table
// also has the rows of it and of the token user links checked: they are made
// those held, whoever wrote them.
// tokenbinding.ErrNeedFull: the delta is for another table; the caller asks
// for the full table, and the table held is kept. A table that cannot be
// stored is used anyway (a revocation must not wait for disk space), and
// stored as soon as it can be. Any other error means that the message was
// refused.
func (s *TokenBindingStore) Apply(msg *pb.TokenBindingTable) error {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	// Only Apply changes the table, so it is safe to read unlocked here.
	next, err := tokenbinding.Apply(s.table, s.hash, msg)
	if err != nil {
		return err
	}
	// In use at once: a revocation must not wait on the disk.
	// tokenbinding.Apply checked the message's hash against the table; only
	// a full table sent without one is hashed here.
	hash := msg.Hash
	if hash == "" {
		hash = next.Hash()
	}
	s.mu.Lock()
	changed := hash != s.hash
	s.table, s.hash = next, hash
	s.version++
	if msg.AgentAppsSet { // the whole list, full table or delta
		listed := make(map[uint32]bool, len(msg.AgentApps))
		for _, id := range msg.AgentApps {
			listed[id] = true
		}
		// The rows' agent flags follow the list.
		changed = changed || !maps.Equal(listed, s.agentApps)
		noteKnownAgents(false, msg.AgentApps...)
		s.agentApps = listed
		// A resolved client's App is the hub's to say once a binding to
		// it is in the table: the list decides from then on, so a demoted
		// App stops being an agent.
		if len(s.resolvedAgents) > 0 {
			for _, b := range next {
				delete(s.resolvedAgents, b.AppID)
			}
		}
	}
	s.mu.Unlock()
	// Of this message only now that it is accepted, and in use at once too.
	s.ApplySPIFFEBindings(msg)

	if msg.Full { // after the table and links it is about
		s.checkTable.Store(true)
		s.checkUsers.Store(true)
		s.lists.store("the token user links", s.storeUserLinks)
	}
	if changed || msg.Full {
		s.lists.store("the token binding table", s.storeTable)
	}
	return nil
}

// storeTable stores the table held: the rows that differ from those stored.
// Also after a write that failed or was cancelled, so that the last write of
// an edge that is stopped is as small as what is not stored.
func (s *TokenBindingStore) storeTable(ctx context.Context) error {
	db := s.db.WithContext(ctx)
	if s.checkTable.Swap(false) {
		s.stored = nil
	}
	s.mu.RLock()
	// Apply replaces both and changes neither.
	table, agents := s.table, s.agentApps
	s.mu.RUnlock()
	is := func(k tokenbinding.Key, b tokenbinding.Binding) database.TokenBinding {
		return bindingRow(k, b, agents)
	}
	var change tableChange[tokenbinding.Key, database.TokenBinding]
	if s.stored == nil {
		var err error
		if change, err = changeOfRows(db, table, func(r *database.TokenBinding) tokenbinding.Key {
			return tokenbinding.Key{IssuerID: r.IssuerID, TenantID: r.TenantID, ClientID: r.ClientID}
		}, is); err != nil {
			return fmt.Errorf("read the token binding table: %w", err)
		}
	} else {
		change = changeOf(s.stored, table, nil, func(k tokenbinding.Key, b tokenbinding.Binding) database.TokenBinding {
			return bindingRow(k, b, s.storedAgents)
		}, is)
	}
	unknown, err := change.store(db, func(tx *gorm.DB) error {
		return change.write(tx, []string{"issuer_id", "tenant_id", "client_id"}, func(k tokenbinding.Key) []interface{} {
			return []interface{}{k.IssuerID, k.TenantID, k.ClientID}
		}, []string{"app_id", "agent", "app_off"})
	})
	switch {
	case err == nil:
		s.stored, s.storedAgents = table, agents
	case unknown:
		s.stored = nil
	}
	return err
}

// bindingRow is the row of a binding, with its App's agent flag of agents.
func bindingRow(k tokenbinding.Key, b tokenbinding.Binding, agents map[uint32]bool) database.TokenBinding {
	return database.TokenBinding{IssuerID: k.IssuerID, TenantID: k.TenantID, ClientID: k.ClientID, AppID: b.AppID, Agent: agents[b.AppID], AppOff: b.Off}
}

// loadBindingRows reads the stored table, and the Apps flagged as agents in it.
func loadBindingRows(db *gorm.DB) (tokenbinding.Table, map[uint32]bool, error) {
	var rows []database.TokenBinding
	if err := db.Find(&rows).Error; err != nil {
		return nil, nil, fmt.Errorf("load the token binding table: %w", err)
	}
	t := make(tokenbinding.Table, len(rows))
	agents := map[uint32]bool{}
	for _, r := range rows {
		t[tokenbinding.Key{IssuerID: r.IssuerID, TenantID: r.TenantID, ClientID: r.ClientID}] = tokenbinding.Binding{AppID: r.AppID, Off: r.AppOff}
		if r.Agent {
			agents[r.AppID] = true
		}
	}
	return t, agents, nil
}

// agentFlagBatch is how many App IDs one agent flag update names.
const agentFlagBatch = 500

// tableChange is what makes a stored table (rows R by key K) the one held.
type tableChange[K comparable, R comparable] struct {
	removed []K
	rows    []R // new or different
	kept    int // rows that stay as they are
}

// changeOf compares the rows a stored table and the one held have. same, if
// not nil, tells without the rows that they are equal.
func changeOf[K comparable, V any, R comparable](stored, next map[K]V, same func(was, is V) bool, was, is func(K, V) R) tableChange[K, R] {
	var c tableChange[K, R]
	for k := range stored {
		if _, ok := next[k]; !ok {
			c.removed = append(c.removed, k)
		}
	}
	for k, v := range next {
		w, ok := stored[k]
		if ok && same != nil && same(w, v) {
			c.kept++
			continue
		}
		row := is(k, v)
		if ok && was(k, w) == row {
			c.kept++
			continue
		}
		c.rows = append(c.rows, row)
	}
	return c
}

// changeOfRows is changeOf against the rows the database has.
func changeOfRows[K comparable, V any, R comparable](db *gorm.DB, next map[K]V, keyOf func(*R) K, is func(K, V) R) (tableChange[K, R], error) {
	var c tableChange[K, R]
	rows, err := db.Model(new(R)).Rows()
	if err != nil {
		return c, err
	}
	defer rows.Close()
	seen := make(map[K]struct{}, len(next))
	for rows.Next() {
		var was R
		if err := db.ScanRows(rows, &was); err != nil {
			return c, err
		}
		k := keyOf(&was)
		v, ok := next[k]
		if !ok {
			c.removed = append(c.removed, k)
			continue
		}
		seen[k] = struct{}{}
		if row := is(k, v); row != was {
			c.rows = append(c.rows, row)
		} else {
			c.kept++
		}
	}
	if err := rows.Err(); err != nil {
		return c, err
	}
	for k, v := range next {
		if _, ok := seen[k]; !ok {
			c.rows = append(c.rows, is(k, v))
		}
	}
	return c, nil
}

// store runs write, which writes the change, inTransaction; not when there is
// none.
func (c tableChange[K, R]) store(db *gorm.DB, write func(*gorm.DB) error) (unknown bool, err error) {
	if len(c.removed)+len(c.rows) == 0 {
		return false, nil
	}
	return inTransaction(db, write)
}

// write writes the change. keys are the key columns, whose values valuesOf
// gives, and columns the others.
func (c tableChange[K, R]) write(tx *gorm.DB, keys []string, valuesOf func(K) []interface{}, columns []string) error {
	const batch = 100
	var row R
	if c.kept == 0 && len(c.removed) > 0 {
		if err := tx.Where("1 = 1").Delete(&row).Error; err != nil {
			return err
		}
		c.removed = nil
	}
	one := "(" + strings.Join(keys, " = ? AND ") + " = ?)"
	for some := range slices.Chunk(c.removed, batch) {
		var values []interface{}
		for _, k := range some {
			values = append(values, valuesOf(k)...)
		}
		where := strings.Repeat(one+" OR ", len(some)-1) + one
		if err := tx.Where(where, values...).Delete(&row).Error; err != nil {
			return err
		}
	}
	if len(c.rows) == 0 {
		return nil
	}
	conflict := clause.OnConflict{DoUpdates: clause.AssignmentColumns(columns)}
	for _, k := range keys {
		conflict.Columns = append(conflict.Columns, clause.Column{Name: k})
	}
	return tx.Clauses(conflict).CreateInBatches(c.rows, batch).Error
}

// inTransaction runs write in a transaction. unknown: whether it was
// committed is not known, so neither is what is stored; after any other
// error everything is as before.
func inTransaction(db *gorm.DB, write func(*gorm.DB) error) (unknown bool, err error) {
	committing := false
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := write(tx); err != nil {
			return err
		}
		committing = true
		return nil
	})
	return err != nil && committing, err
}
