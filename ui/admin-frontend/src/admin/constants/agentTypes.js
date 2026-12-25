/**
 * Agent message chunk types from backend SSE stream
 */
export const AGENT_CHUNK_TYPES = {
  CONTENT: 'CONTENT',
  TOOL_CALL: 'TOOL_CALL',
  TOOL_RESULT: 'TOOL_RESULT',
  THINKING: 'THINKING',
  ERROR: 'ERROR',
  DONE: 'DONE',
};

/**
 * Agent message chunk type labels for display
 */
export const AGENT_CHUNK_TYPE_LABELS = {
  [AGENT_CHUNK_TYPES.CONTENT]: 'Response',
  [AGENT_CHUNK_TYPES.TOOL_CALL]: 'Tool Call',
  [AGENT_CHUNK_TYPES.TOOL_RESULT]: 'Tool Result',
  [AGENT_CHUNK_TYPES.THINKING]: 'Thinking',
  [AGENT_CHUNK_TYPES.ERROR]: 'Error',
  [AGENT_CHUNK_TYPES.DONE]: 'Completed',
};

/**
 * The plugin_type values of plugins that have the agent hook. The API derives
 * plugin_type from the hooks (GetCapabilityCategory in models/plugin.go) and
 * does not return the hooks themselves, only the primary one. Pinned by
 * TestGetCapabilityCategory_Agent in models.
 */
const AGENT_PLUGIN_TYPES = ['Agent Plugin', 'Agent + UI', 'Gateway + Agent', 'Full-Stack Plugin'];

/**
 * Check if a plugin is an agent plugin
 */
export const isAgentPlugin = (plugin) => AGENT_PLUGIN_TYPES.includes(plugin?.pluginType);

/**
 * Agent status types
 */
export const AGENT_STATUS = {
  ACTIVE: 'active',
  INACTIVE: 'inactive',
};

export default {
  AGENT_CHUNK_TYPES,
  AGENT_CHUNK_TYPE_LABELS,
  AGENT_STATUS,
  isAgentPlugin,
};
