package services

import (
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"google.golang.org/protobuf/proto"
)

// Agent Apps on the edge (TAS-84 znqr.12). The snapshot's agent Apps, with
// their status and identity bindings, are held in memory as a registry,
// installed after each apply (an edge restarted without a control plane
// applies its stored snapshot again, which installs it again).

// installedAgents is the agent registry of the snapshot last applied, with
// the statuses of the suspended agent list last pushed (TAS-124) when there
// is one.
var installedAgents atomic.Pointer[agentregistry.Registry]

// agentState is what the installed registry is built from: the snapshot's
// agent Apps, and the suspended agent Apps the control plane pushes with
// the token binding table (statusSet false: none pushed, or an older
// control plane, and the snapshot's statuses hold). The list comes within
// about a second of a change, the snapshot only with the next push of the
// configuration, so the list's statuses win and outlive a snapshot
// install. Process-wide, like the registry.
var agentState struct {
	mu         sync.Mutex
	snapshot   []*pb.AgentAppConfig
	statusSet  bool
	suspended  map[uint32]bool
	statusHash string // tokenbinding.AgentStatusHash of the list; "" when none is held
}

// installAgentApps holds a snapshot's agent Apps.
func installAgentApps(cfgs []*pb.AgentAppConfig) {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	agentState.snapshot = cfgs
	rebuildAgentsLocked()
}

// InstallAgentStatus holds the suspended agent Apps the control plane sent
// with a token binding table (TokenBindingTable.suspended_agent_apps): an
// agent App listed is refused with agent_suspended, and one not listed is
// served, whatever the snapshot says. set false (a full table from an
// older control plane) drops the list: the snapshot's statuses hold again.
func InstallAgentStatus(set bool, suspended []uint32) {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	agentState.statusSet = set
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

// AgentStatusHash is the hash of the suspended agent list held ("" when
// none is), compared with HeartbeatResponse.agent_status_hash.
func AgentStatusHash() string {
	agentState.mu.Lock()
	defer agentState.mu.Unlock()
	return agentState.statusHash
}

// rebuildAgentsLocked installs the registry of agentState.
func rebuildAgentsLocked() {
	cfgs := agentState.snapshot
	if agentState.statusSet {
		cfgs = make([]*pb.AgentAppConfig, 0, len(agentState.snapshot))
		for _, c := range agentState.snapshot {
			if c == nil {
				continue
			}
			suspended := agentState.suspended[c.AppId]
			if suspended == (c.Status != models.AgentStatusActive) {
				cfgs = append(cfgs, c)
				continue
			}
			c = proto.Clone(c).(*pb.AgentAppConfig)
			if suspended {
				c.Status = models.AgentStatusSuspended
			} else {
				c.Status = models.AgentStatusActive
			}
			cfgs = append(cfgs, c)
		}
	}
	installedAgents.Store(agentregistry.New(cfgs))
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

// InstalledAgents returns the agent registry of the snapshot last applied:
// empty before the first.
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
