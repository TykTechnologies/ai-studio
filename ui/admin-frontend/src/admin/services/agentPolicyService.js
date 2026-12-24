import apiClient from "../utils/apiClient";
import { readBlobError } from "./projectGovernanceService";

const base = (id) => `/policy-packs/${encodeURIComponent(id)}`;
// The policy goes out as the text that was edited: parsing it would drop what
// AI Studio should refuse, such as a key that is there twice.
const withPolicy = (text, rest) => `{"policy":${text},${JSON.stringify(rest).slice(1)}`;
const JSON_BODY = { headers: { "Content-Type": "application/json" } };
const data = (response) => response.data?.data;

// The policies of coding agents (TAS-100): policy-packs:read, write, delete
// and publish. A request that puts a policy in force takes the agent types
// the admin confirmed; see usePolicyConfirmation.
export const agentPolicyService = {
  list: async () => data(await apiClient.get("/policy-packs")) || [],
  get: async (id) => data(await apiClient.get(base(id))),
  create: async (input) => data(await apiClient.post("/policy-packs", input)),
  update: async (id, input) => data(await apiClient.put(base(id), input)),
  remove: (id) => apiClient.delete(base(id)),
  // Newest first, without the policy documents.
  versions: async (id) => data(await apiClient.get(`${base(id)}/versions`)) || [],
  version: async (id, version) => data(await apiClient.get(`${base(id)}/versions/${encodeURIComponent(version)}`)),
  // text is a policy as JSON. A preview stores nothing.
  preview: async (id, text) =>
    data(await apiClient.post(`${base(id)}/preview`, withPolicy(text, { version: "" }), JSON_BODY)),
  publish: async (id, text, confirmed) =>
    data(await apiClient.post(`${base(id)}/versions`, withPolicy(text, { confirmed_agent_types: confirmed }), JSON_BODY)),
  rollback: async (id, version, confirmed) =>
    data(await apiClient.post(`${base(id)}/rollback`, { version, confirmed_agent_types: confirmed })),
  // Of one policy, or of all.
  assignments: async (id) => data(await apiClient.get("/policy-assignments", { params: { pack_id: id } })) || [],
  // The agent types that a published version can be assigned to.
  agentTypes: async (id, version) =>
    data(await apiClient.post(`${base(id)}/preview`, { version })).agents.map((a) => a.agent_type),
  // Enterprise Edition: a zip file as { blob, name }.
  machinePack: async (id, version, input) => {
    try {
      const response = await apiClient.post(`${base(id)}/versions/${encodeURIComponent(version)}/mdm-pack`, input, {
        responseType: "blob",
      });
      const name = /filename="([^"]+)"/.exec(response.headers?.["content-disposition"])?.[1];
      return { blob: response.data, name: name || `${id}-v${version}.zip` };
    } catch (error) {
      throw await readBlobError(error);
    }
  },
  // Both take a full administrator.
  assign: async (input) => data(await apiClient.put("/policy-assignments", input)),
  unassign: (assignmentId) => apiClient.delete(`/policy-assignments/${assignmentId}`),
};
