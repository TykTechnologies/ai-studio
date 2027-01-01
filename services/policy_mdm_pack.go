package services

import (
	"errors"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/services/mdmpack"
	"github.com/TykTechnologies/midsommar/v2/services/toolrules"
)

// PolicyMDMPackInput says what machines a pack is for.
type PolicyMDMPackInput struct {
	Version   string
	AgentType string
	Platform  mdmpack.Platform
	// Delivery is emit.Machine for settings that are complete on the machine,
	// or emit.Served for what the machine needs where Studio serves the rest.
	// By default it is how the agent type gets an assigned policy.
	Delivery  emit.Delivery
	ProjectID *uint
	// StudioURL and SignInURL are as in PolicyPreviewInput.
	StudioURL string
	SignInURL func(agentType string) string
	// Confirmed are the agent types that the admin confirms, as for Publish.
	Confirmed []string
}

// MDMPack builds the files that put a published version of a pack on managed
// machines. As they put it in force there, the same is refused and has to be
// confirmed as for publishing.
func (s *PolicyPackService) MDMPack(packs mdmpack.Service, id string, in PolicyMDMPackInput) (*mdmpack.Pack, error) {
	switch {
	case in.AgentType == "":
		return nil, policyPackInvalid("agent_type is required")
	case !slices.Contains(mdmpack.Platforms, in.Platform):
		return nil, policyPackInvalid("platform must be macos, windows or linux")
	case in.Version == "":
		return nil, policyPackInvalid("version is required")
	case in.Delivery == emit.User:
		return nil, policyPackInvalid("delivery must be machine or served")
	}
	preview, err := s.Preview(id, PolicyPreviewInput{
		Version: in.Version, ProjectID: in.ProjectID, AgentTypes: []string{in.AgentType},
		Delivery: in.Delivery, Platform: string(in.Platform), StudioURL: in.StudioURL, SignInURL: in.SignInURL,
	})
	if err != nil {
		return nil, err
	}
	agent := preview.Agents[0]
	if agent.Refused != "" {
		return nil, policyPackInvalid("%s gets no settings from this policy: %s", in.AgentType, agent.Refused)
	}
	if in.Delivery == emit.Served && !slices.Contains(managedAgentTypes, in.AgentType) {
		return nil, policyPackInvalid("%s", notServed(in.AgentType))
	}
	// What only concerns another platform is not about these machines.
	elsewhere := func(w emit.Warning) bool { return w.Platform != "" && w.Platform != string(in.Platform) }
	agent.Warnings = slices.DeleteFunc(agent.Warnings, elsewhere)
	agent.NotEnforced = slices.DeleteFunc(agent.NotEnforced, elsewhere)
	agent.MayFail = slices.DeleteFunc(agent.MayFail, elsewhere)
	agent.NeedsConfirmation = agent.needsConfirmation()
	if agent.NeedsConfirmation && !slices.Contains(in.Confirmed, in.AgentType) {
		return nil, &PolicyConfirmationError{Reports: []AgentPolicyReport{agent.AgentPolicyReport}}
	}
	v, err := s.Version(id, in.Version)
	if err != nil {
		return nil, err
	}
	seed, err := toolrules.Seed(s.db, in.StudioURL, in.AgentType, v)
	if err != nil {
		return nil, err
	}
	pack, err := packs.Build(mdmpack.Input{
		PackID: id, Version: in.Version, Checksum: preview.Checksum,
		AgentType: in.AgentType, Platform: in.Platform, Delivery: agent.Delivery,
		StudioURL: in.StudioURL, Seed: seed,
		Files: agent.Files, Warnings: agent.Warnings, NotEnforced: agent.NotEnforced,
	})
	if errors.Is(err, mdmpack.ErrNothing) {
		return nil, policyPackInvalid("%s", err)
	}
	return pack, err
}
