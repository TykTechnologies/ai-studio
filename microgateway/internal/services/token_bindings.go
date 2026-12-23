package services

import (
	"fmt"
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
// applied is stored (database.TokenBinding) before it is used, and loaded
// at start, so a restarted edge refuses a revoked client from its first
// request, before the control plane answers.
type TokenBindingStore struct {
	db *gorm.DB

	// applyMu serialises Apply; mu guards the table, held only to read it
	// or swap it, so lookups never wait on the database.
	applyMu sync.Mutex
	mu      sync.RWMutex
	table   tokenbinding.Table
	hash    string
	// unstored: the stored table is not the one held (a write failed), so
	// the next Apply stores the whole table, not a delta. Under applyMu.
	unstored bool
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
	// answeredGroups is, by user, the token that the groups of ReplaceUser's
	// last links followed, until a whole list has them.
	answeredGroups map[uint]answeredGroups
	// agentApps is the bound Apps that are agents, as the last table said
	// (TokenBindingTable.agent_apps, whole on every message, which
	// replaces it). resolvedAgents is the agent Apps of clients the control
	// plane resolved (ProvisionTokenClientResponse.agent), until their
	// binding arrives. Both under mu.
	agentApps      map[uint32]bool
	resolvedAgents map[uint32]bool
	// spiffe is the live SPIFFE bindings (spiffe_bindings.go), under mu.
	spiffe spiffeBindings
	// lists stores the agent lists (agentState) and the SPIFFE bindings.
	lists *hubLists

	// maxAge, confirmed and the rest: token_bindings_age.go.
	maxAge         time.Duration
	confirmed      atomic.Int64
	confirmedSaved time.Time
	linksUnstored  bool
	flagsUnstored  bool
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
		t[tokenbinding.Key{IssuerID: r.IssuerID, TenantID: r.TenantID, ClientID: r.ClientID}] = tokenbinding.Binding{AppID: r.AppID, Off: r.AppOff}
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
	s := &TokenBindingStore{db: db, table: t, hash: t.Hash(), users: users, agentApps: agents, spiffe: loadSPIFFEBindings(lists), lists: lists}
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

// ApplyAgentLists holds and stores the agent lists sent with a table
// (grpc.AgentListsSink): the edge's agent registry, which is process-wide
// (installAgentLists), and which stored Apps are agents. They are used
// before they are stored, and also when they cannot be. The error is that of
// the stored Apps' flags; the lists are stored in the background.
func (s *TokenBindingStore) ApplyAgentLists(msg *pb.TokenBindingTable) error {
	installAgentLists(msg)
	if !msg.AgentsSet {
		return nil
	}
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	err := database.NoteWrite(database.WriteConfiguration, storeAgentAppFlags(s.db))
	s.flagsUnstored = err != nil
	if err != nil {
		return fmt.Errorf("store which Apps are agents: %w", err)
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

// Apply applies a table or delta from the control plane and stores the
// result. tokenbinding.ErrNeedFull: the delta is for another table; the
// caller asks for the full table, and the table held is kept. A table that
// cannot be stored is used anyway (a revocation must not wait for disk
// space) and the error returned; the next table stored replaces it whole.
// A delta is stored as its rows only.
func (s *TokenBindingStore) Apply(msg *pb.TokenBindingTable) error {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	// Only Apply changes the table, so it is safe to read unlocked here.
	next, err := tokenbinding.Apply(s.table, s.hash, msg)
	if err != nil {
		return err
	}
	// In use at once (a revocation must not wait on the disk), then stored.
	// tokenbinding.Apply checked the message's hash against the table; only
	// a full table sent without one is hashed here.
	hash := msg.Hash
	if hash == "" {
		hash = next.Hash()
	}
	s.mu.Lock()
	s.table, s.hash = next, hash
	s.version++
	// promoted and demoted: the Apps the list makes agents, and no longer
	// agents, against the one held (which the stored flags follow).
	var promoted, demoted []uint32
	if msg.AgentAppsSet { // the whole list, full table or delta
		listed := make(map[uint32]bool, len(msg.AgentApps))
		for _, id := range msg.AgentApps {
			listed[id] = true
			if !s.agentApps[id] {
				promoted = append(promoted, id)
			}
		}
		for id := range s.agentApps {
			if !listed[id] {
				demoted = append(demoted, id)
			}
		}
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
	agents := make(map[uint32]bool, len(s.agentApps))
	for id := range s.agentApps {
		agents[id] = true
	}
	s.mu.Unlock()
	// Of this message only now that it is accepted, and in use at once too.
	s.ApplySPIFFEBindings(msg)

	// A full table replaces the stored one; a delta writes only its rows.
	if msg.Full || s.unstored {
		err = s.db.Transaction(func(tx *gorm.DB) error { return replaceTokenBindings(tx, next, agents) })
	} else {
		err = s.db.Transaction(func(tx *gorm.DB) error {
			if err := writeTokenBindingDelta(tx, msg, agents); err != nil {
				return err
			}
			return storeAgentFlags(tx, promoted, demoted)
		})
	}
	s.unstored = err != nil
	if err = database.NoteWrite(database.WriteConfiguration, err); err != nil {
		return fmt.Errorf("store the token binding table (it is used, but a restart before the next change loads the previous one): %w", err)
	}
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
	for k, b := range t {
		rows = append(rows, database.TokenBinding{IssuerID: k.IssuerID, TenantID: k.TenantID, ClientID: k.ClientID, AppID: b.AppID, Agent: agents[b.AppID], AppOff: b.Off})
	}
	return tx.CreateInBatches(rows, 100).Error
}

// agentFlagBatch is how many App IDs one agent flag update names.
const agentFlagBatch = 500

// storeAgentFlags stores the agent flags a list changed: the rows of the
// Apps it made agents, and of those it no longer lists. A message whose
// only change is the agent list changes no rows, and a restart must load
// the list it set; an unchanged list writes nothing.
func storeAgentFlags(tx *gorm.DB, promoted, demoted []uint32) error {
	for _, c := range []struct {
		ids   []uint32
		agent bool
	}{{promoted, true}, {demoted, false}} {
		for start := 0; start < len(c.ids); start += agentFlagBatch {
			end := min(start+agentFlagBatch, len(c.ids))
			if err := tx.Model(&database.TokenBinding{}).Where("app_id IN ?", c.ids[start:end]).
				Update("agent", c.agent).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// writeTokenBindingDelta stores a delta's removed and changed rows.
func writeTokenBindingDelta(tx *gorm.DB, msg *pb.TokenBindingTable, agents map[uint32]bool) error {
	for _, b := range msg.Removed {
		if b == nil {
			continue
		}
		if err := tx.Where("issuer_id = ? AND tenant_id = ? AND client_id = ?", b.IssuerId, b.TenantId, b.ClientId).
			Delete(&database.TokenBinding{}).Error; err != nil {
			return err
		}
	}
	rows := make([]database.TokenBinding, 0, len(msg.Bindings))
	for _, b := range msg.Bindings {
		if b != nil {
			rows = append(rows, database.TokenBinding{IssuerID: b.IssuerId, TenantID: b.TenantId, ClientID: b.ClientId, AppID: b.AppId, Agent: agents[b.AppId], AppOff: b.AppOff})
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "issuer_id"}, {Name: "tenant_id"}, {Name: "client_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"app_id", "agent", "app_off"}),
	}).CreateInBatches(rows, 100).Error
}
