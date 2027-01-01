import apiClient from "../utils/apiClient";

// Agent Call Tracing read API (Enterprise). The sessions list always goes
// through the POST query endpoint so client-supplied identifiers (end user,
// external session id) and name filters never reach a URL or an access log;
// the in-session find term is likewise sent in a body.

const BASE = "/agent-tracing";

const agentTracingService = {
  listSessions: (query) => apiClient.post(`${BASE}/sessions/query`, query).then((r) => r.data),
  getSession: (sessionId) => apiClient.get(`${BASE}/sessions/${sessionId}`).then((r) => r.data),
  listSpans: (sessionId, params = {}) =>
    apiClient.get(`${BASE}/sessions/${sessionId}/spans`, { params }).then((r) => r.data),
  // The coding sessions with calls of the session, latest first, and the usage
  // records of a model call, oldest first (TAS-156). Both need analytics:read.
  codingSessions: (sessionId) => apiClient.get(`${BASE}/sessions/${sessionId}/coding-sessions`).then((r) => r.data),
  spanCalls: (spanId, appId) =>
    apiClient.get(`${BASE}/spans/${spanId}/coding-calls`, { params: { app_id: appId } }).then((r) => r.data),
  // What tool rules denied or asked about in the session, oldest first, each
  // with how near it could be placed (TAS-138). Needs tool-decisions:read.
  toolDecisions: (sessionId) => apiClient.get(`${BASE}/sessions/${sessionId}/tool-decisions`).then((r) => r.data),
  // Trace and span ids are unique only within an App, so both need it.
  getTrace: (traceId, appId, params = {}) =>
    apiClient.get(`${BASE}/traces/${traceId}`, { params: { ...params, app_id: appId } }).then((r) => r.data),
  getSpan: (spanId, appId) =>
    apiClient.get(`${BASE}/spans/${spanId}`, { params: { app_id: appId } }).then((r) => r.data),
  // What a tool step's result cost in the context of its coding session.
  getSpanContextCost: (spanId, appId, signal) =>
    apiClient.get(`${BASE}/spans/${spanId}/context-cost`, { params: { app_id: appId }, signal }).then((r) => r.data),
  // The integrity alerts that have this call recorded; also needs agent-integrity:read.
  spanIntegrityAlerts: (spanId, appId) =>
    apiClient.get(`${BASE}/spans/${spanId}/integrity-alerts`, { params: { app_id: appId } }).then((r) => r.data),
  // Captured content of one part (audited server-side, jyx.26).
  getPayload: (spanId, appId, part, maxBytes) =>
    apiClient
      .get(`${BASE}/spans/${spanId}/payloads/${part}`, { params: { app_id: appId, ...(maxBytes ? { max_bytes: maxBytes } : {}) } })
      .then((r) => r.data),
  // Synchronous export (jyx.27): the file as a Blob.
  exportSession: (sessionId, format, content) =>
    apiClient
      .get(`${BASE}/sessions/${sessionId}/export`, { params: { format, content: Boolean(content) }, responseType: "blob" })
      .then((r) => r.data),
  // Install-wide tracing settings, read-only (environment variables), e.g.
  // the content ceiling and default (jyx.172).
  getConfig: () => apiClient.get(`${BASE}/config`).then((r) => r.data),
  search: (sessionId, q, limit) =>
    apiClient.post(`${BASE}/sessions/${sessionId}/search`, { q, ...(limit ? { limit } : {}) }).then((r) => r.data),
};

export default agentTracingService;
