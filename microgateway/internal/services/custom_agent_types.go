package services

import (
	"sync/atomic"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// agentMatcher detects coding agents with the custom agent types of the
// last snapshot; nil detects only the built-in ones.
var agentMatcher atomic.Pointer[agentident.Matcher]

// InstalledAgentMatcher is the current matcher of coding agents.
func InstalledAgentMatcher() *agentident.Matcher { return agentMatcher.Load() }

// installCustomAgentTypes holds a snapshot's custom agent types. One the
// edge cannot use is left out: detection is information only.
func installCustomAgentTypes(cfgs []*pb.CustomAgentTypeConfig) {
	if len(cfgs) == 0 {
		agentMatcher.Store(nil)
		return
	}
	agents := make([]agentident.CustomAgent, 0, len(cfgs))
	for _, c := range cfgs {
		agents = append(agents, agentident.CustomAgent{Type: c.GetAgentType(), Pattern: c.GetUserAgentPattern()})
	}
	m, err := agentident.NewMatcher(agents)
	if err != nil {
		log.Warn().Err(err).Msg("Some custom agent types are not detected")
	}
	agentMatcher.Store(m)
}
