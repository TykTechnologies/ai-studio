package services

import (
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
// namespace unlicensed) clears nothing: the last list is held (pushedHeld;
// statusSet false), which is stored too, so that a restart answers the same.
// A held list is no longer kept current, so the newer of it and the snapshot
// is used: each list has the snapshot it was received over (snapshotID), and
// another one was applied after it.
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
	pushedOver string // snapshotID when pushed was received
	sent       map[uint32]*pb.AgentAppConfig
	sentOver   string // snapshotID when the last of sent was received
	snapshot   []*pb.AgentAppConfig
	snapshotID string // agentSnapshotID; "" before a snapshot is applied
	// statusSet: the control plane sends the suspended list (when it last
	// did, after a restart). suspended is the last one either way.
	statusSet  bool
	suspended  map[uint32]bool
	statusOver string // snapshotID when suspended was received
	statusHash string // tokenbinding.AgentStatusHash of the list; "" when none was sent since the start
	known      map[uint32]bool
	unchecked  bool
	lists      *hubLists
}

// agentSnapshotID tells one snapshot from another: the one an edge applies
// again after a restart has the ID it had.
func agentSnapshotID(config *pb.ConfigurationSnapshot) string {
	return config.Version + "/" + config.Checksum
}

// installAgentApps holds the agent Apps of the snapshot id names.
func installAgentApps(id string, cfgs []*pb.AgentAppConfig) {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	agentState.snapshot, agentState.snapshotID = cfgs, id
	rebuildAgentsLocked()
}

// snapshotAfterLocked reports whether the snapshot held was applied after a
// list received over the snapshot named over.
func snapshotAfterLocked(over string) bool {
	return agentState.snapshotID != "" && agentState.snapshotID != over
}

// installAgentLists holds the agent lists of a token binding message, then
// stores those that changed. All of them take effect at once, and before the
// write: a suspension must not wait for the disk. The error is that of the
// write, which is repeated in the background.
//
//   - agents: every agent this edge may serve, so an App it does not list is
//     no agent (unless it was sent since).
//   - suspended_agent_apps: an agent App listed is refused with
//     agent_suspended, and one not listed is served, whatever the snapshot
//     says.
//
// A full message without a list says that the control plane does not send it
// (any more): the last one is held. An agent only it has stays one, and one
// it has suspended stays so until a control plane says otherwise. A delta
// without the agents says nothing about them.
func installAgentLists(msg *pb.TokenBindingTable) error {
	st := &agentState
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	st.mu.Lock()
	switch {
	case msg.AgentStatusSet:
		st.suspended = make(map[uint32]bool, len(msg.SuspendedAgentApps))
		for _, id := range msg.SuspendedAgentApps {
			st.suspended[id] = true
		}
		st.statusSet, st.statusOver, st.statusHash = true, st.snapshotID, tokenbinding.AgentStatusHash(msg.SuspendedAgentApps)
	case msg.Full:
		st.statusSet, st.statusHash = false, ""
	}
	switch {
	case msg.AgentsSet:
		holdPushedLocked(msg.Agents)
		st.pushedOver, st.unchecked = st.snapshotID, false
	case msg.Full:
		if st.unchecked && msg.AgentStatusSet {
			// All this control plane sends. An agents list that cannot be
			// read is replaced by none.
			st.unchecked = false
			if st.pushed == nil {
				st.pushed = map[uint32]*pb.AgentAppConfig{}
			}
		}
		st.pushedHeld, st.pushedHash = st.pushed != nil, ""
	}
	followed := st.pushedHeld && msg.AgentStatusSet
	if followed {
		st.pushed = withStatuses(st.pushed, st.suspended)
	}
	rebuildAgentsLocked()
	lists, rows := st.lists, map[string]proto.Message{}
	if st.suspended != nil && (msg.AgentStatusSet || msg.Full) {
		rows[hubListSuspendedAgents] = &pb.TokenBindingTable{SuspendedAgentApps: slices.Sorted(maps.Keys(st.suspended)), AgentStatusSet: st.statusSet, BaseHash: st.statusOver}
	}
	if st.pushed != nil && (msg.AgentsSet || msg.Full || followed) {
		rows[hubListAgents] = &pb.TokenBindingTable{Agents: sortedAgents(st.pushed), AgentsSet: !st.pushedHeld, BaseHash: st.pushedOver}
	}
	st.mu.Unlock()
	return lists.put(rows)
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

// withStatuses is agents with the statuses of a suspended list
// (statusFrom). agents and its entries are left as they are.
func withStatuses(agents map[uint32]*pb.AgentAppConfig, suspended map[uint32]bool) map[uint32]*pb.AgentAppConfig {
	next := maps.Clone(agents)
	for id, c := range agents {
		if status := statusFrom(c.Status, suspended[id], true); status != c.Status {
			c = proto.Clone(c).(*pb.AgentAppConfig)
			c.Status = status
			next[id] = c
		}
	}
	return next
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
	agentState.lists.putLater(hubListSentAgents, &pb.TokenBindingTable{Agents: sortedAgents(agentState.sent), AgentsSet: true, BaseHash: agentState.sentOver})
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
		st.sentOver = msg.BaseHash
	}
	if msg := read(hubListAgents); msg != nil {
		holdPushedLocked(msg.Agents)
		st.pushedOver = msg.BaseHash
		if !msg.AgentsSet {
			st.pushedHeld, st.pushedHash = true, ""
		}
	}
	if msg := read(hubListSuspendedAgents); msg != nil {
		st.statusSet, st.statusOver = msg.AgentStatusSet, msg.BaseHash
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
	st := &agentState
	st.mu.Lock()
	defer st.mu.Unlock()
	changed, newer := false, snapshotAfterLocked(st.sentOver)
	for _, app := range apps {
		if app == nil || app.Agent == nil || st.pushed[app.Id] != nil && !st.pushedHeld ||
			!newer && proto.Equal(st.sent[app.Id], app.Agent) {
			continue
		}
		if st.sent == nil {
			st.sent = map[uint32]*pb.AgentAppConfig{}
		}
		if st.known == nil {
			st.known = map[uint32]bool{}
		}
		if !changed && newer {
			// sentOver is of them all: those the snapshot has too are older
			// than it.
			for _, c := range st.snapshot {
				if c != nil {
					delete(st.sent, c.AppId)
				}
			}
			st.sentOver = st.snapshotID
		}
		st.sent[app.Id], st.known[app.Id] = app.Agent, true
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
// agents a pushed list left (installAgentLists). Apps stored later bring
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

// ForgetAgents drops every agent held in memory, as the end of the process
// does. For tests, whose processes serve as several edges.
func ForgetAgents() {
	st := &agentState
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pushed, st.pushedHash, st.pushedHeld, st.pushedOver = nil, "", false, ""
	st.sent, st.sentOver, st.snapshot, st.snapshotID = nil, "", nil, ""
	st.statusSet, st.suspended, st.statusOver, st.statusHash = false, nil, "", ""
	st.known, st.unchecked, st.lists = nil, false, nil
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
	live := st.pushed != nil && !st.pushedHeld
	// The list is used first while the control plane sends it, and after
	// that until a snapshot is applied, which is the newer then.
	listFirst := live || st.pushedHeld && !snapshotAfterLocked(st.pushedOver)
	inSnapshot := make(map[uint32]*pb.AgentAppConfig, len(st.snapshot))
	for _, c := range st.snapshot {
		if c != nil {
			inSnapshot[c.AppId] = c
		}
	}
	// An App sent since the list is newer than the entry of a held one, and
	// older than a snapshot applied after it.
	sent := maps.Clone(st.sent)
	if !live && snapshotAfterLocked(st.sentOver) {
		maps.DeleteFunc(sent, func(id uint32, _ *pb.AgentAppConfig) bool { return inSnapshot[id] != nil })
	}
	for id, c := range st.pushed {
		if !listFirst {
			break // after the others, below
		}
		if e := sent[id]; e != nil { // only while the list is held
			c = proto.Clone(c).(*pb.AgentAppConfig)
			c.MinAssurance, c.AgentType, c.Name = e.MinAssurance, e.AgentType, e.Name
			if st.statusSet || c.Status == models.AgentStatusActive {
				c.Status = e.Status
			}
		}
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
	// After a restart, a snapshot applied after the suspended list may have
	// the newer suspension (one the list's write failed for).
	reactivates := st.statusSet && (st.statusHash != "" || !snapshotAfterLocked(st.statusOver))
	// An entry that is not pushed: with the suspended list's status, and
	// without the bindings a pushed agent has (one moved between agents).
	add := func(c *pb.AgentAppConfig, bindings []*pb.AgentBindingConfig, mayReactivate bool) {
		suspended := st.suspended[c.AppId]
		if p := st.pushed[c.AppId]; p != nil && !st.statusSet && p.Status != models.AgentStatusActive {
			suspended = true // the last list's, and nobody has said otherwise
		}
		listed[c.AppId] = true
		e := &pb.AgentAppConfig{AppId: c.AppId, AgentType: c.AgentType, Status: statusFrom(c.Status, suspended, reactivates && mayReactivate), MinAssurance: c.MinAssurance, Name: c.Name}
		for _, b := range bindings {
			if b != nil && !claimed[key(b)] {
				e.Bindings = append(e.Bindings, b)
			}
		}
		out = append(out, e)
	}
	for id, c := range sent {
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
	if !listFirst {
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
