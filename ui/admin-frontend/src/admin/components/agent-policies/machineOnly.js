/**
 * The agent type that gets a policy only from files on the machine: AI Studio
 * has settings for it, but does not send them. Those that it sends are
 * managedAgentTypes in services/managed_settings_service.go.
 */
export const MACHINE_ONLY = "opencode";

export const isMachineOnly = (agentType) => agentType === MACHINE_ONLY;
