package services

import (
	"sync/atomic"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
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

// InstalledAgents returns the agent registry of the snapshot last applied:
// empty before the first.
func InstalledAgents() *agentregistry.Registry {
	if r := installedAgents.Load(); r != nil {
		return r
	}
	return agentregistry.New(nil)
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
