package services

import (
	"strconv"
	"sync/atomic"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"google.golang.org/protobuf/proto"
)

// Agent Apps on the edge (TAS-84 znqr.12). The snapshot's agent Apps, with
// their status and identity bindings, are held in memory as a registry,
// installed after each apply (an edge restarted without a control plane
// applies its stored snapshot again, which installs it again).

// installedAgents is the agent registry of the snapshot last applied.
var installedAgents atomic.Pointer[agentregistry.Registry]

// installAgentApps holds a snapshot's agent Apps.
func installAgentApps(cfgs []*pb.AgentAppConfig) {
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
