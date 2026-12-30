/**
 * The agent types that get a policy only from files on the machine: AI Studio
 * has settings for them, but does not send them. Those that it sends are
 * managedAgentTypes in services/managed_settings_service.go.
 */
export const MACHINE_ONLY = ["opencode", "grok_build"];

export const isMachineOnly = (agentType) => MACHINE_ONLY.includes(agentType);
