package services

import (
	"context"
	"fmt"
	"maps"
	"sync"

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
	// stored is the table as the database has it, nil when a failed write
	// left that open, and storedAgents the Apps flagged in it. Used only by
	// storeTable, whose calls lists makes one at a time.
	stored       tokenbinding.Table
	storedAgents map[uint32]bool
}

// NewTokenBindingStore loads the stored table.
func NewTokenBindingStore(db *gorm.DB) (*TokenBindingStore, error) {
	return NewNamespaceTokenBindingStore(db, "")
}

// NewNamespaceTokenBindingStore is NewTokenBindingStore for an edge of a
// namespace: the control plane's lists stored for another one are not used.
func NewNamespaceTokenBindingStore(db *gorm.DB, namespace string) (*TokenBindingStore, error) {
	var rows []database.TokenBinding
	if err := db.Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("load the token binding table: %w", err)
	}
	t := make(tokenbinding.Table, len(rows))
	agents := map[uint32]bool{}
	for _, r := range rows {
		t[tokenbinding.Key{IssuerID: r.IssuerID, TenantID: r.TenantID, ClientID: r.ClientID}] = r.AppID
		if r.Agent {
			agents[r.AppID] = true
		}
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
	return &TokenBindingStore{db: db, table: t, hash: t.Hash(), users: users, agentApps: agents, spiffe: loadSPIFFEBindings(lists), lists: lists, stored: t, storedAgents: agents}, nil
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
		s.lists.store("which Apps are agents", func(ctx context.Context) error { return storeAgentAppFlags(s.db.WithContext(ctx)) })
	}
	return nil
}

// AgentsHash is the hash of the agent Apps held.
func (s *TokenBindingStore) AgentsHash() string { return AgentsHash() }

// AgentStatusHash is the hash of the suspended agent Apps held.
func (s *TokenBindingStore) AgentStatusHash() string { return AgentStatusHash() }

// Lookup returns the App a client is bound to.
func (s *TokenBindingStore) Lookup(issuerID uint32, tenantID, clientID string) (appID uint32, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	appID, ok = s.table[tokenbinding.Key{IssuerID: issuerID, TenantID: tenantID, ClientID: clientID}]
	return appID, ok
}

// Apply applies a table or delta from the control plane and has the result
// stored in the background, when it is another one than before.
// tokenbinding.ErrNeedFull: the delta is for another table; the caller asks
// for the full table, and the table held is kept. A table that cannot be
// stored is used anyway (a revocation must not wait for disk space), and
// stored as soon as it can be.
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
			for _, app := range next {
				delete(s.resolvedAgents, app)
			}
		}
	}
	s.mu.Unlock()
	// Of this message only now that it is accepted, and in use at once too.
	s.ApplySPIFFEBindings(msg)

	if changed {
		s.lists.store("the token binding table", s.storeTable)
	}
	return nil
}

// storeTable stores the table held: the rows that differ from those stored,
// or, when a failed write left open what is stored, the whole table.
func (s *TokenBindingStore) storeTable(ctx context.Context) error {
	s.mu.RLock()
	// Apply replaces both and changes neither.
	table, agents := s.table, s.agentApps
	s.mu.RUnlock()
	stored, storedAgents := s.stored, s.storedAgents
	s.stored = nil
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if stored == nil {
			return replaceTokenBindings(tx, table, agents)
		}
		return writeTokenBindingChanges(tx, stored, table, storedAgents, agents)
	})
	if err != nil {
		return err
	}
	s.stored, s.storedAgents = table, agents
	return nil
}

// replaceTokenBindings stores t in place of the stored table.
func replaceTokenBindings(tx *gorm.DB, t tokenbinding.Table, agents map[uint32]bool) error {
	if err := tx.Where("1 = 1").Delete(&database.TokenBinding{}).Error; err != nil {
		return err
	}
	if len(t) == 0 {
		return nil
	}
	rows := make([]database.TokenBinding, 0, len(t))
	for k, app := range t {
		rows = append(rows, database.TokenBinding{IssuerID: k.IssuerID, TenantID: k.TenantID, ClientID: k.ClientID, AppID: app, Agent: agents[app]})
	}
	return tx.CreateInBatches(rows, 100).Error
}

// agentFlagBatch is how many App IDs one agent flag update names.
const agentFlagBatch = 500

// writeTokenBindingChanges deletes the rows of stored that next does not
// have, and writes those that are new or have another App or agent flag.
func writeTokenBindingChanges(tx *gorm.DB, stored, next tokenbinding.Table, storedAgents, agents map[uint32]bool) error {
	for k := range stored {
		if _, ok := next[k]; ok {
			continue
		}
		if err := tx.Where("issuer_id = ? AND tenant_id = ? AND client_id = ?", k.IssuerID, k.TenantID, k.ClientID).
			Delete(&database.TokenBinding{}).Error; err != nil {
			return err
		}
	}
	var rows []database.TokenBinding
	for k, app := range next {
		if was, ok := stored[k]; !ok || was != app || storedAgents[app] != agents[app] {
			rows = append(rows, database.TokenBinding{IssuerID: k.IssuerID, TenantID: k.TenantID, ClientID: k.ClientID, AppID: app, Agent: agents[app]})
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "issuer_id"}, {Name: "tenant_id"}, {Name: "client_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"app_id", "agent"}),
	}).CreateInBatches(rows, 100).Error
}
