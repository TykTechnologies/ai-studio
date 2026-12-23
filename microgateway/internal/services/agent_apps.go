package services

import (
	"maps"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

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
// The control plane may push what it read a while ago, so a snapshot read
// after a list was is the newer (snapshotAfterLocked): its entries are
// used before the list's, with its bindings only, and the suspended list
// reactivates none it has suspended. That list still suspends, whatever the
// snapshot says: an agent resumed waits for the next list at worst.
//
// These lists are in memory: an edge restarted without its control plane
// has the stored snapshot only. known, which is stored (apps.agent, and
// with the token bindings), then tells it which Apps are agents all the
// same: one without an entry is refused as Unresolved, never served as an
// ordinary App.
var agentState struct {
	mu         sync.Mutex
	pushed     map[uint32]*pb.AgentAppConfig
	pushedHash string    // tokenbinding.AgentsHash of pushed; "" when none is held
	pushedAt   time.Time // when the control plane had read pushed (read_at); zero when it did not say
	sent       map[uint32]sentAgent
	snapshot   []*pb.AgentAppConfig
	snapshotAt time.Time // when the control plane began to read snapshot, like pushedAt
	statusSet  bool
	suspended  map[uint32]bool
	statusAt   time.Time // when suspended was read, like pushedAt
	statusHash string    // tokenbinding.AgentStatusHash of the list; "" when none is held
	known      map[uint32]bool
}

// sentAgent is an agent entry that came with its App, and when.
type sentAgent struct {
	cfg *pb.AgentAppConfig
	at  time.Time
}

// sentAgentMinAge is how long an entry sent with an App outlives pushed
// lists without it: such a list may have been read before the App was an
// agent. The control plane reads a list at most 25 s before it sends it
// (grpc.tokenBindingsCacheMaxAge); a minute leaves room for the way here.
// An entry older than that is of an App the control plane has deleted, or
// moved to another namespace, since.
const sentAgentMinAge = time.Minute

// installAgentApps holds the agent Apps of a snapshot read at readAt.
func installAgentApps(cfgs []*pb.AgentAppConfig, readAt time.Time) {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	agentState.snapshot, agentState.snapshotAt = cfgs, readAt
	rebuildAgentsLocked()
}

// snapshotAfterLocked reports whether the snapshot was read after a list
// was, by the control plane's database's clock. Not when either time is
// missing: the list is used first then.
func snapshotAfterLocked(readAt time.Time) bool {
	return !readAt.IsZero() && agentState.snapshotAt.After(readAt)
}

// installPushedAgents holds the agent Apps a token binding table lists
// (TokenBindingTable.agents): every agent this edge may serve, so an App it
// does not list is no agent (unless it was sent since, sentAgentMinAge). set false (a full
// table from an older control plane) drops the list.
func installPushedAgents(set bool, cfgs []*pb.AgentAppConfig, readAt time.Time) {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	agentState.pushed, agentState.pushedHash, agentState.pushedAt = nil, "", readAt
	if set {
		agentState.pushed, agentState.pushedHash = make(map[uint32]*pb.AgentAppConfig, len(cfgs)), tokenbinding.AgentsHash(cfgs)
		agentState.known = make(map[uint32]bool, len(cfgs))
		for _, c := range cfgs {
			if c != nil {
				agentState.pushed[c.AppId], agentState.known[c.AppId] = c, true
				delete(agentState.sent, c.AppId)
			}
		}
		for id, a := range agentState.sent {
			if time.Since(a.at) >= sentAgentMinAge {
				delete(agentState.sent, id)
				continue
			}
			agentState.known[id] = true
		}
		if snapshotAfterLocked(readAt) {
			for _, c := range agentState.snapshot {
				if c != nil {
					agentState.known[c.AppId] = true
				}
			}
		}
	}
	rebuildAgentsLocked()
}

// AgentsHash is the hash of the agent Apps last pushed ("" when none were),
// compared with HeartbeatResponse.agents_hash. Also "" while a newer
// snapshot with other agents is used before them: the control plane does
// not send a list again that it sent last, so when the agents are back to
// what it says, only this has the edge ask for it (znqr.346).
func AgentsHash() string {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	if snapshotAfterLocked(agentState.pushedAt) && tokenbinding.AgentsHash(agentState.snapshot) != agentState.pushedHash {
		return ""
	}
	return agentState.pushedHash
}

// noteSentAgents holds the agent entries of Apps the control plane sent on
// request (AppConfig.agent), before the Apps are stored and can be served.
func noteSentAgents(apps ...*pb.AppConfig) {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	changed := false
	for _, app := range apps {
		if app == nil || app.Agent == nil || agentState.pushed[app.Id] != nil {
			continue
		}
		if agentState.sent == nil {
			agentState.sent = map[uint32]sentAgent{}
		}
		if agentState.known == nil {
			agentState.known = map[uint32]bool{}
		}
		changed = changed || !agentState.known[app.Id] || !proto.Equal(agentState.sent[app.Id].cfg, app.Agent)
		agentState.sent[app.Id], agentState.known[app.Id] = sentAgent{cfg: app.Agent, at: time.Now()}, true
	}
	if changed {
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
// served, whatever the snapshot says. set false (a full table from an
// older control plane) drops the list: the snapshot's statuses hold again.
func InstallAgentStatus(set bool, suspended []uint32, readAt time.Time) {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	agentState.statusSet, agentState.statusAt = set, readAt
	agentState.suspended, agentState.statusHash = nil, ""
	if set {
		agentState.suspended = make(map[uint32]bool, len(suspended))
		for _, id := range suspended {
			agentState.suspended[id] = true
		}
		agentState.statusHash = tokenbinding.AgentStatusHash(suspended)
	}
	rebuildAgentsLocked()
}

// ForgetAgents drops every agent held in memory, as the end of the process
// does. For tests, whose processes serve as several edges.
func ForgetAgents() {
	st := &agentState
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pushed, st.pushedHash, st.sent, st.snapshot = nil, "", nil, nil
	st.pushedAt, st.statusAt, st.snapshotAt = time.Time{}, time.Time{}, time.Time{}
	st.statusSet, st.suspended, st.statusHash, st.known = false, nil, "", nil
	rebuildAgentsLocked()
}

// AgentStatusHash is the hash of the suspended agent list held ("" when
// none is), compared with HeartbeatResponse.agent_status_hash. Also "" while
// a newer snapshot has others suspended, as in AgentsHash.
func AgentStatusHash() string {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	if snapshotAfterLocked(agentState.statusAt) {
		var suspended []uint32
		for _, c := range agentState.snapshot {
			if c != nil && c.Status != models.AgentStatusActive {
				suspended = append(suspended, c.AppId)
			}
		}
		if tokenbinding.AgentStatusHash(suspended) != agentState.statusHash {
			return ""
		}
	}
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
	inSnapshot := make(map[uint32]*pb.AgentAppConfig, len(st.snapshot))
	for _, c := range st.snapshot {
		if c != nil {
			inSnapshot[c.AppId] = c
		}
	}
	// A newer snapshot's entries come first, with their bindings.
	newer := snapshotAfterLocked(st.pushedAt)
	if newer {
		for _, c := range inSnapshot {
			for _, b := range c.Bindings {
				if b != nil {
					claimed[key(b)] = true
				}
			}
		}
	}
	for id, c := range st.pushed {
		if newer {
			if inSnapshot[id] != nil {
				continue // added below
			}
			c = proto.Clone(c).(*pb.AgentAppConfig)
			c.Bindings = slices.DeleteFunc(c.Bindings, func(b *pb.AgentBindingConfig) bool { return b == nil || claimed[key(b)] })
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
	// An entry that is not pushed: with the suspended list's status, and
	// without the bindings a pushed agent has (one moved between agents).
	add := func(c *pb.AgentAppConfig, bindings []*pb.AgentBindingConfig, mayReactivate bool) {
		status := c.Status
		if st.statusSet && st.suspended[c.AppId] != (status != models.AgentStatusActive) {
			if st.suspended[c.AppId] {
				status = models.AgentStatusSuspended
			} else if mayReactivate && !snapshotAfterLocked(st.statusAt) {
				status = models.AgentStatusActive
			}
		}
		listed[c.AppId] = true
		e := &pb.AgentAppConfig{AppId: c.AppId, AgentType: c.AgentType, Status: status, MinAssurance: c.MinAssurance, Name: c.Name}
		for _, b := range bindings {
			if b != nil && (newer || !claimed[key(b)]) {
				e.Bindings = append(e.Bindings, b)
			}
		}
		out = append(out, e)
	}
	for id, a := range st.sent {
		if c := a.cfg; !listed[id] {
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
	installedAgents.Store(agentregistry.NewKnowing(out, st.known))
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
	return authidentity.NewError(authidentity.ErrAgentSuspended, detail).ForApp(appID)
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
