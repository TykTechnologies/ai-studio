package services

import (
	"errors"
	"maps"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// PortalAgentRegisteredFlag is the governance flag that says an agent
// registered in the portal without a token client is complete: everything
// the registration stores for it is there, so an approver may accept it. A
// pending project agent has it next to TokenClientPendingApprovalFlag;
// without it, an agent with no token client binding is still being
// registered or provisioned, and is not approved.
//
// It is a contract between the registration, which writes it last, and the
// Enterprise projects service, which reads it (IsPortalAgentRegistered), not
// text for display. Only MarkPortalAgentRegistered writes it:
// SetAppGovernanceState, which plugins can call, refuses it, and App edits
// never write governance flags. It goes when TokenClientPendingApprovalFlag
// is cleared, in the same write.
const PortalAgentRegisteredFlag = "portal_agent_registered"

// portalAgentRegisteredValue is the flag's value. The flag counts, not its
// value.
const portalAgentRegisteredValue = "true"

// ErrReservedGovernanceFlag is returned when a caller of
// SetAppGovernanceState names a flag that only Studio writes.
var ErrReservedGovernanceFlag = errors.New("flag " + PortalAgentRegisteredFlag + " is set only by Studio, when an agent's registration is complete")

// IsPortalAgentRegistered reports whether the App carries
// PortalAgentRegisteredFlag.
func IsPortalAgentRegistered(app *models.App) bool {
	flags, _ := app.Metadata[AppGovernanceFlagsKey].(map[string]interface{})
	_, ok := flags[PortalAgentRegisteredFlag]
	return ok
}

// MarkPortalAgentRegistered records that the agent's registration is
// complete (PortalAgentRegisteredFlag): the registration's last step.
func (s *Service) MarkPortalAgentRegistered(appID uint, reason, setBy string) error {
	_, _, err := s.setAppGovernanceState(appID, nil, map[string]string{PortalAgentRegisteredFlag: portalAgentRegisteredValue}, reason, setBy)
	return err
}

// clearPortalAgentRegistered adds clearing PortalAgentRegisteredFlag to
// flags that clear TokenClientPendingApprovalFlag: a decided agent is not
// left marked.
func clearPortalAgentRegistered(flags map[string]string) map[string]string {
	if v, ok := flags[TokenClientPendingApprovalFlag]; !ok || v != "" {
		return flags
	}
	out := maps.Clone(flags)
	out[PortalAgentRegisteredFlag] = ""
	return out
}
