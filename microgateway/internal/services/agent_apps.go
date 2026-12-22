package services

import (
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"google.golang.org/protobuf/proto"
)

// Agent Apps on the edge (TAS-84 znqr.12). The snapshot's agent Apps, with
// their status and identity bindings, are held in memory as a registry,
// installed after each apply (an edge restarted without a control plane
// applies its stored snapshot again, which installs it again).

// installedAgents is the agent registry requests are resolved with
// (agentState).
var installedAgents atomic.Pointer[agentregistry.Registry]

// agentState is what the installed registry is built from. Process-wide,
// like the registry.
//
// The control plane sends an agent App three ways, and the first that has
// it is used, App by App: with the token binding table (pushed), within
// about a second of a change; with the App itself, when this edge asked for
// it (sent), until the table lists it; in the snapshot, only with the next
// push of the configuration. So an agent just created is served, with its
// minimum assurance, and one just suspended is refused, before anybody
// pushes. An older control plane pushes only which agents are suspended
// (suspended, statusSet), which overrides the snapshot's statuses.
//
// The lists are stored too (lists), so an edge restarted without its
// control plane goes by the last ones it received, over its stored
// snapshot. When they cannot be read (unchecked), agent Apps and tokens with
// an actor are refused as Unresolved until the control plane sends one.
// known, which is stored with the Apps (apps.agent) and the token bindings,
// tells which Apps are agents all the same: one without an entry is refused
// as Unresolved, never served as an ordinary App.
//
// A control plane that does not send a list (an older one; one that has the
// namespace unlicensed) clears nothing: see installPushedAgents and
// InstallAgentStatus.
var agentState struct {
	// applyMu is held over a change to the pushed or suspended list and its
	// write, taken before mu, which is never held over a write: noteSentAgents
	// takes it inside a transaction.
	applyMu    sync.Mutex
	mu         sync.Mutex
	pushed     map[uint32]*pb.AgentAppConfig
	pushedHash string // tokenbinding.AgentsHash of pushed; "" when the control plane sent none
	// pushedHeld: the control plane does not send the list any more, and
	// pushed is the last one it sent.
	pushedHeld bool
	sent       map[uint32]*pb.AgentAppConfig
	snapshot   []*pb.AgentAppConfig
	statusSet  bool
	suspended  map[uint32]bool
	statusHash string // tokenbinding.AgentStatusHash of the list; "" when none is held
	known      map[uint32]bool
	unchecked  bool
	lists      *hubLists
}

// installAgentApps holds a snapshot's agent Apps.
func installAgentApps(cfgs []*pb.AgentAppConfig) {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	agentState.snapshot = cfgs
	rebuildAgentsLocked()
}

// installPushedAgents holds the agent Apps a token binding table lists
// (TokenBindingTable.agents): every agent this edge may serve, so an App it
// does not list is no agent (unless it was sent since). The list is stored
// first; the error is that of the write, and the list is used all the same.
//
// set false (a full table without the list) keeps the last one: the
// snapshot's entries are used before its entries, but an agent only it has
// stays one, and one it has suspended stays so, until the control plane
// says which are (InstallAgentStatus).
func installPushedAgents(set bool, cfgs []*pb.AgentAppConfig) error {
	st := &agentState
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	if !set {
		st.mu.Lock()
		st.pushedHeld, st.pushedHash = st.pushed != nil, ""
		follow := st.pushedHeld && st.statusSet
		suspended := st.suspended
		rebuildAgentsLocked()
		st.mu.Unlock()
		if follow {
			return followStatus(suspended)
		}
		return nil
	}
	err := agentLists().put(hubListAgents, &pb.TokenBindingTable{Agents: cfgs, AgentsSet: true})
	st.mu.Lock()
	defer st.mu.Unlock()
	holdPushedLocked(cfgs)
	st.unchecked = false
	rebuildAgentsLocked()
	return err
}

// holdPushedLocked makes cfgs the pushed list.
func holdPushedLocked(cfgs []*pb.AgentAppConfig) {
	st := &agentState
	st.pushed, st.pushedHash, st.pushedHeld = make(map[uint32]*pb.AgentAppConfig, len(cfgs)), tokenbinding.AgentsHash(cfgs), false
	st.known = make(map[uint32]bool, len(cfgs))
	listed := false
	for _, c := range cfgs {
		if c == nil {
			continue
		}
		st.pushed[c.AppId], st.known[c.AppId] = c, true
		if st.sent[c.AppId] != nil {
			delete(st.sent, c.AppId)
			listed = true
		}
	}
	for id := range st.sent {
		st.known[id] = true
	}
	if listed {
		storeSentLocked()
	}
}

// agentLists is where the lists are stored.
func agentLists() *hubLists {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	return agentState.lists
}

// followStatus gives the entries of a pushed list that is no longer sent the
// statuses of the suspended list, which is, stored before they are used.
// Under applyMu.
func followStatus(suspended map[uint32]bool) error {
	st := &agentState
	st.mu.Lock()
	next, changed := withStatuses(st.pushed, suspended)
	st.mu.Unlock()
	if !changed {
		return nil
	}
	err := agentLists().put(hubListAgents, &pb.TokenBindingTable{Agents: sortedAgents(next), AgentsSet: true})
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pushed = next
	rebuildAgentsLocked()
	return err
}

// withStatuses is agents with the statuses of a suspended list (statusFrom),
// and whether any changed. agents and its entries are left as they are.
func withStatuses(agents map[uint32]*pb.AgentAppConfig, suspended map[uint32]bool) (map[uint32]*pb.AgentAppConfig, bool) {
	next, changed := maps.Clone(agents), false
	for id, c := range agents {
		if status := statusFrom(c.Status, suspended[id], true); status != c.Status {
			c = proto.Clone(c).(*pb.AgentAppConfig)
			c.Status = status
			next[id], changed = c, true
		}
	}
	return next, changed
}

// statusFrom is an entry's status when the suspended list has its App
// (suspended; a revoked agent stays revoked) or, mayReactivate, does not.
func statusFrom(status string, suspended, mayReactivate bool) string {
	switch {
	case suspended && status == models.AgentStatusActive:
		return models.AgentStatusSuspended
	case !suspended && mayReactivate:
		return models.AgentStatusActive
	}
	return status
}

func sortedAgents(m map[uint32]*pb.AgentAppConfig) []*pb.AgentAppConfig {
	out := make([]*pb.AgentAppConfig, 0, len(m))
	for _, id := range slices.Sorted(maps.Keys(m)) {
		out = append(out, m[id])
	}
	return out
}

// storeSentLocked stores the entries sent with an App, in the background:
// noteSentAgents may run inside the transaction that stores the Apps, which
// stores that they are agents.
func storeSentLocked() {
	agentState.lists.putLater(hubListSentAgents, &pb.TokenBindingTable{Agents: sortedAgents(agentState.sent), AgentsSet: true})
}

// restoreAgents starts from the lists stored in lists, which takes the
// later ones.
func restoreAgents(lists *hubLists) {
	agentState.applyMu.Lock()
	defer agentState.applyMu.Unlock()
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	st := &agentState
	st.lists, st.unchecked = lists, false
	read := func(kind string) *pb.TokenBindingTable {
		msg := &pb.TokenBindingTable{}
		found, err := lists.load(kind, msg)
		switch {
		case err != nil:
			// An App sent on request is known as an agent by its row.
			st.unchecked = st.unchecked || kind != hubListSentAgents
			log.Error().Err(err).Msg("Agent Apps, and tokens with an actor, are refused with 503 until the control plane sends its agents")
		case found:
			return msg
		}
		return nil
	}
	known := st.known
	if msg := read(hubListSentAgents); msg != nil {
		st.sent = make(map[uint32]*pb.AgentAppConfig, len(msg.Agents))
		for _, c := range msg.Agents {
			st.sent[c.AppId] = c
		}
	}
	if msg := read(hubListAgents); msg != nil {
		holdPushedLocked(msg.Agents)
	}
	if msg := read(hubListSuspendedAgents); msg != nil {
		// Only its suspensions: the snapshot, or the agents list, which is
		// stored after it, may be the newer.
		st.suspended = make(map[uint32]bool, len(msg.SuspendedAgentApps))
		for _, id := range msg.SuspendedAgentApps {
			st.suspended[id] = true
		}
	}
	if st.known == nil {
		st.known = map[uint32]bool{}
	}
	maps.Copy(st.known, known)
	for id := range st.sent {
		st.known[id] = true
	}
	rebuildAgentsLocked()
}

// AgentsHash is the hash of the agent Apps last pushed ("" when none were),
// compared with HeartbeatResponse.agents_hash.
func AgentsHash() string {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	return agentState.pushedHash
}

// noteSentAgents holds the agent entries of Apps the control plane sent on
// request (AppConfig.agent), before the Apps are stored and can be served.
func noteSentAgents(apps ...*pb.AppConfig) {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	changed := false
	for _, app := range apps {
		if app == nil || app.Agent == nil || agentState.pushed[app.Id] != nil && !agentState.pushedHeld ||
			proto.Equal(agentState.sent[app.Id], app.Agent) {
			continue
		}
		if agentState.sent == nil {
			agentState.sent = map[uint32]*pb.AgentAppConfig{}
		}
		if agentState.known == nil {
			agentState.known = map[uint32]bool{}
		}
		agentState.sent[app.Id], agentState.known[app.Id] = app.Agent, true
		changed = true
	}
	if changed {
		storeSentLocked()
		rebuildAgentsLocked()
	}
}

// noteKnownAgents adds Apps known to be agents. reset forgets the others
// first: what this edge stored is loaded.
func noteKnownAgents(reset bool, ids ...uint32) {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	changed := reset
	if reset || agentState.known == nil {
		agentState.known = map[uint32]bool{}
	}
	for _, id := range ids {
		if !agentState.known[id] {
			agentState.known[id] = true
			changed = true
		}
	}
	if changed {
		rebuildAgentsLocked()
	}
}

// loadAgentFlags lists the Apps stored as agents (database.App.Agent).
func loadAgentFlags(db *gorm.DB) ([]uint32, error) {
	var ids []uint32
	err := db.Unscoped().Model(&database.App{}).Where("agent = ?", true).Pluck("id", &ids).Error
	return ids, err
}

// storeAgentAppFlags makes the stored Apps' agent flags those of known, the
// agents a pushed list left (installPushedAgents). Apps stored later bring
// their own.
func storeAgentAppFlags(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		stored, err := loadAgentFlags(tx)
		if err != nil {
			return err
		}
		// Read after the flags: an App is noted before it is stored, so one
		// stored meanwhile is not taken for one the list dropped.
		agentState.mu.Lock()
		known := maps.Clone(agentState.known)
		agentState.mu.Unlock()
		held := make(map[uint32]bool, len(stored))
		var demoted []uint32
		for _, id := range stored {
			held[id] = true
			if !known[id] {
				demoted = append(demoted, id)
			}
		}
		var promoted []uint32
		for id := range known {
			if !held[id] {
				promoted = append(promoted, id)
			}
		}
		if err := setAgentAppFlags(tx, promoted, true); err != nil {
			return err
		}
		return setAgentAppFlags(tx, demoted, false)
	})
}

// setAgentAppFlags sets the agent flag of the stored Apps of ids.
func setAgentAppFlags(tx *gorm.DB, ids []uint32, agent bool) error {
	for start := 0; start < len(ids); start += agentFlagBatch {
		end := min(start+agentFlagBatch, len(ids))
		// UpdateColumn: updated_at is what the credential sync compares.
		if err := tx.Unscoped().Model(&database.App{}).Where("id IN ? AND agent <> ?", ids[start:end], agent).
			UpdateColumn("agent", agent).Error; err != nil {
			return err
		}
	}
	return nil
}

// InstallAgentStatus holds the suspended agent Apps the control plane sent
// with a token binding table (TokenBindingTable.suspended_agent_apps): an
// agent App listed is refused with agent_suspended, and one not listed is
// served, whatever the snapshot says. The list is stored first; the error is
// that of the write, and the list is used all the same. set false (a full
// table from an older control plane) keeps the suspensions of the last
// list, and the snapshot's statuses hold for the other agents.
func InstallAgentStatus(set bool, suspended []uint32) error {
	st := &agentState
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	if !set {
		st.mu.Lock()
		defer st.mu.Unlock()
		st.statusSet, st.statusHash = false, ""
		rebuildAgentsLocked()
		return nil
	}
	err := agentLists().put(hubListSuspendedAgents, &pb.TokenBindingTable{SuspendedAgentApps: suspended, AgentStatusSet: true})
	listed := make(map[uint32]bool, len(suspended))
	for _, id := range suspended {
		listed[id] = true
	}
	st.mu.Lock()
	st.statusSet, st.suspended, st.statusHash, st.unchecked = true, listed, tokenbinding.AgentStatusHash(suspended), false
	held := st.pushedHeld
	rebuildAgentsLocked()
	st.mu.Unlock()
	if held {
		err = errors.Join(err, followStatus(listed))
	}
	return err
}

// ForgetAgents drops every agent held in memory, as the end of the process
// does. For tests, whose processes serve as several edges.
func ForgetAgents() {
	st := &agentState
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pushed, st.pushedHash, st.pushedHeld, st.sent, st.snapshot = nil, "", false, nil, nil
	st.statusSet, st.suspended, st.statusHash, st.known, st.unchecked, st.lists = false, nil, "", nil, false, nil
	rebuildAgentsLocked()
}

// AgentStatusHash is the hash of the suspended agent list held ("" when
// none is), compared with HeartbeatResponse.agent_status_hash.
func AgentStatusHash() string {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	return agentState.statusHash
}

// rebuildAgentsLocked installs the registry of agentState.
func rebuildAgentsLocked() {
	st := &agentState
	out := make([]*pb.AgentAppConfig, 0, len(st.pushed)+len(st.sent)+len(st.snapshot))
	listed := map[uint32]bool{}
	type binding struct {
		kind, tenant, value string
		issuer              uint32
	}
	claimed := map[binding]bool{}
	key := func(b *pb.AgentBindingConfig) binding { return binding{b.Kind, b.TenantId, b.Value, b.IssuerId} }
	pushed := st.pushed
	if st.pushedHeld {
		pushed = nil // after the others, below
	}
	for id, c := range pushed {
		if st.suspended[id] && c.Status == models.AgentStatusActive {
			// The suspended list is newer when it came without the agents
			// (to a namespace no longer licensed). It suspends a pushed
			// entry and never reactivates one.
			c = proto.Clone(c).(*pb.AgentAppConfig)
			c.Status = models.AgentStatusSuspended
		}
		listed[id] = true
		for _, b := range c.Bindings {
			if b != nil {
				claimed[key(b)] = true
			}
		}
		out = append(out, c)
	}
	// An entry that is not pushed: with the suspended list's status, and
	// without the bindings a pushed agent has (one moved between agents).
	add := func(c *pb.AgentAppConfig, bindings []*pb.AgentBindingConfig, mayReactivate bool) {
		suspended := st.suspended[c.AppId]
		if p := st.pushed[c.AppId]; p != nil && !st.statusSet && p.Status != models.AgentStatusActive {
			suspended = true // the last list's, and nobody has said otherwise
		}
		listed[c.AppId] = true
		e := &pb.AgentAppConfig{AppId: c.AppId, AgentType: c.AgentType, Status: statusFrom(c.Status, suspended, st.statusSet && mayReactivate), MinAssurance: c.MinAssurance, Name: c.Name}
		for _, b := range bindings {
			if b != nil && !claimed[key(b)] {
				e.Bindings = append(e.Bindings, b)
			}
		}
		out = append(out, e)
	}
	inSnapshot := make(map[uint32]*pb.AgentAppConfig, len(st.snapshot))
	for _, c := range st.snapshot {
		if c != nil {
			inSnapshot[c.AppId] = c
		}
	}
	for id, c := range st.sent {
		if !listed[id] {
			// Sent without its bindings. Newer than the suspended list, so
			// a suspension it carries stands.
			add(c, inSnapshot[id].GetBindings(), false)
		}
	}
	for _, c := range st.snapshot {
		if c != nil && !listed[c.AppId] {
			add(c, c.Bindings, true)
		}
	}
	if st.pushedHeld {
		// Last: what the entries above do not have. An agent only the last
		// list has, and the bindings it adds to one the snapshot has.
		byID := make(map[uint32]*pb.AgentAppConfig, len(out))
		for _, c := range out {
			byID[c.AppId] = c
			for _, b := range c.Bindings {
				claimed[key(b)] = true
			}
		}
		for _, c := range sortedAgents(st.pushed) {
			have := byID[c.AppId]
			if have == nil {
				add(c, c.Bindings, true)
				continue
			}
			for _, b := range c.Bindings {
				if b != nil && !claimed[key(b)] {
					have.Bindings = append(have.Bindings, b)
				}
			}
		}
	}
	build := agentregistry.NewKnowing
	if st.unchecked {
		build = agentregistry.NewUnchecked
	}
	installedAgents.Store(build(out, st.known))
}

// storeAgentAppsActive undoes, for the edge's own store, the hub's
// mixed-version projection: a suspended or revoked agent App arrives
// inactive, so that edges without an agent registry refuse it. Only an App
// the hub holds active is in the snapshot, so an agent App listed in
// agent_apps is stored active, and this edge refuses it from the registry
// with agent_suspended rather than as an inactive App. config may be the
// snapshot as received, which is stored as it is: a snapshot that needs a
// change is copied first.
func storeAgentAppsActive(config *pb.ConfigurationSnapshot) *pb.ConfigurationSnapshot {
	listed := map[uint32]bool{}
	for _, a := range config.AgentApps {
		if a != nil {
			listed[a.AppId] = true
		}
	}
	var out *pb.ConfigurationSnapshot
	for i, app := range config.Apps {
		if app == nil || app.IsActive || !listed[app.Id] {
			continue
		}
		if out == nil {
			out = proto.Clone(config).(*pb.ConfigurationSnapshot)
		}
		out.Apps[i].IsActive = true
	}
	if out == nil {
		return config
	}
	return out
}

// InstalledAgents returns the agent registry (agentState): empty before the
// control plane sent an agent.
func InstalledAgents() *agentregistry.Registry {
	if r := installedAgents.Load(); r != nil {
		return r
	}
	return agentregistry.New(nil)
}

// agentSuspended is the refusal (403 agent_suspended, contract section 5)
// for a credential of a suspended or revoked agent App (TAS-84 znqr.135).
func agentSuspended(appID uint) *authidentity.Error {
	detail := agentregistry.ReasonAgentSuspended
	if appID != 0 {
		detail += ": app " + strconv.FormatUint(uint64(appID), 10)
	}
	return authidentity.NewError(authidentity.ErrAgentSuspended, detail)
}

// suspendedAgentApp is the refusal for a credential of appID when the
// installed registry holds appID as a suspended or revoked agent App, or
// nil. A registry that has not caught up yet leaves the credential to the
// other checks, which refuse it too (the hub sends such an App inactive and
// its token client off the binding table).
func suspendedAgentApp(appID uint) *authidentity.Error {
	if a := InstalledAgents().Agent(appID); a != nil && !a.Usable() {
		return agentSuspended(appID)
	}
	return nil
}

// TokenIssuerID returns the id of the installed token issuer slug names
// (0 when none is).
func TokenIssuerID(slug string) uint {
	snap := installedTokenAuth.Load()
	if snap == nil || slug == "" {
		return 0
	}
	for _, is := range snap.issuers {
		if is.Slug == slug {
			return uint(is.Id)
		}
	}
	return 0
}
