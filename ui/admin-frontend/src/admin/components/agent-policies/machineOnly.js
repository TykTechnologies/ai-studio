/**
 * The agent types that get a policy only from files on the machine: AI Studio
 * has settings for them, but does not send them. Those that it sends are
 * managedAgentTypes in services/managed_settings_service.go.
 */
export const MACHINE_ONLY = ["copilot", "gemini_cli", "grok_build", "opencode"];

/** Those of them that have a setup in the Portal. */
export const PORTAL_SETUP = ["copilot", "gemini_cli"];

export const isMachineOnly = (agentType) => MACHINE_ONLY.includes(agentType);
