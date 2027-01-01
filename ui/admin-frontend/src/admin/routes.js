import React from "react";
import { Navigate, useParams } from "react-router-dom";
import PrefixRedirect from "./components/common/PrefixRedirect";
import Users from "./pages/Users";
import UserDetails from "./components/users/UserDetails";
import UserForm from "./components/users/UserForm";

import Groups from "./pages/groups/Groups";
import GroupDetail from "./components/groups/GroupDetail";
import GroupForm from "./components/groups/GroupForm";

import LLMList from "./pages/LLMList";
import LLMDetails from "./components/llms/LLMDetails";
import LLMModelDetails from "./components/llms/LLMModelDetails";
import LLMForm from "./components/llms/LLMForm";

import LLMSettingsList from "./pages/LLMSettingsList";
import LLMSettingsDetails from "./components/llm-settings/LLMSettingsDetails";
import LLMSettingsForm from "./components/llm-settings/LLMSettingsForm";

import ModelPriceList from "./pages/ModelPriceList";
import ModelPriceDetail from "./components/model-prices/ModelPriceDetail";
import ModelPriceForm from "./components/model-prices/ModelPriceForm";

import DatasourceList from "./pages/DatasourceList";
import DatasourceDetails from "./components/datasources/DatasourceDetails";
import DatasourceForm from "./components/datasources/DatasourceForm";

import ToolList from "./pages/ToolList";
import ToolDetails from "./components/tools/ToolDetails";
import ToolForm from "./components/tools/ToolForm";

import MetadataSchemas from "./pages/MetadataSchemas";
import MetadataSchemaForm from "./pages/MetadataSchemaForm";
import MetadataVocabularies from "./pages/MetadataVocabularies";
import MetadataCompliance from "./pages/MetadataCompliance";

import CatalogueList from "./pages/CatalogueList";
import CatalogueDetails from "./components/catalogues/CatalogueDetails";
import CatalogueForm from "./components/catalogues/CatalogueForm";

import DataCatalogList from "./pages/DataCatalogList";
import DataCatalogDetail from "./components/data-catalogs/DataCatalogDetail";
import DataCatalogForm from "./components/data-catalogs/DataCatalogForm";

import ToolCatalogueList from "./pages/ToolCatalogueList";
import ToolCatalogueDetails from "./components/tool-catalogues/ToolCatalogueDetails";
import ToolCatalogueForm from "./components/tool-catalogues/ToolCatalogueForm";

import FilterList from "./pages/FilterList";
import FilterDetails from "./components/filters/FilterDetails";
import FilterForm from "./components/filters/FilterForm";

import AppList from "./pages/AppList";
import AppDetails from "./components/apps/AppDetails";
import AppForm from "./components/apps/AppForm";

import ChatList from "./pages/ChatList";
import ChatDetails from "./components/chats/ChatDetails";
import ChatForm from "./components/chats/ChatForm";
import UserMessageLog from "./components/users/UserMessageLog";

import Secrets from "./pages/Secrets";
import SecretDetails from "./components/secrets/SecretDetails";
import SecretForm from "./components/secrets/SecretForm";

import Dashboard from "./pages/Dashboard";
import Overview from "./pages/Overview";

import SSOProfiles from "./pages/SSOProfiles";
import SSOProfileEditor from "./components/sso-profiles/SSOProfileEditor";
import SSOProfileDetails from "./components/sso-profiles/SSOProfileDetails";

import EdgeGatewaysPage from "./pages/EdgeGatewaysPage";
import PluginsPage from "./pages/PluginsPage";

import AgentList from "./pages/AgentList";
import AgentDetail from "./components/agents/AgentDetail";
import AgentIdentities from "./pages/AgentIdentities";
import AgentIdentityDetail from "./pages/AgentIdentityDetail";
import IdentityBudgets from "./pages/IdentityBudgets";
import AgentForm from "./components/agents/AgentForm";

import Marketplace from "./components/marketplace/Marketplace";
import MarketplaceSettings from "./pages/MarketplaceSettings";
import BrandingSettings from "./pages/BrandingSettings";
import RateLimitingSettings from "./pages/RateLimitingSettings";
import RetentionSettings from "./pages/RetentionSettings";
import SpendAnomalies from "./pages/SpendAnomalies";
import AnomalyLinkRedirect from "./components/spend-anomalies/AnomalyLinkRedirect";
import TokenAuthenticationSettings from "./pages/TokenAuthenticationSettings";
import SignInClientsSettings from "./pages/SignInClientsSettings";
import ContextLedgerSettings from "./pages/ContextLedgerSettings";
import Taxonomies from "./pages/Taxonomies";
import TaxonomyDetail from "./pages/TaxonomyDetail";
import License from "./pages/License";
import RequireOwner from "./components/rbac/RequireOwner";

import ModelRouterList from "./pages/ModelRouterList";
import ModelRouterDetails from "./components/model-routers/ModelRouterDetails";
import ModelRouterForm from "./components/model-routers/ModelRouterForm";
import SemanticRouterList from "./pages/SemanticRouterList";
import EmbedderList from "./pages/EmbedderList";
import EmbedderDetails from "./components/embedders/EmbedderDetails";
import EmbedderForm from "./components/embedders/EmbedderForm";
import SemanticRouterDetails from "./components/semantic-routers/SemanticRouterDetails";
import SemanticRouterForm from "./components/semantic-routers/SemanticRouterForm";

import ComplianceOverview from "./pages/ComplianceOverview";
import AuditTrail from "./pages/AuditTrail";
import AgentSessions from "./pages/AgentSessions";
import CodingSessions from "./pages/CodingSessions";
import CodingSessionDetail from "./pages/CodingSessionDetail";
import ContextCost from "./pages/ContextCost";
import DeveloperCosts from "./pages/DeveloperCosts";
import VendorUsage from "./pages/VendorUsage";
import BypassFindings from "./pages/BypassFindings";
import WhatIfRun from "./pages/WhatIfRun";
import WhatIfRuns from "./pages/WhatIfRuns";
import AgentTypes from "./pages/AgentTypes";
import AgentPolicies from "./pages/AgentPolicies";
import AgentPolicyDetail from "./pages/AgentPolicyDetail";
import AgentPolicyEditor from "./pages/AgentPolicyEditor";
import PolicyStatus from "./pages/PolicyStatus";
import ToolDecisions from "./pages/ToolDecisions";
import IntegrityAlerts from "./pages/IntegrityAlerts";
import IntegrityAlertDetail from "./pages/IntegrityAlertDetail";
import AgentSessionDetail from "./pages/AgentSessionDetail";
import Webhooks from "./pages/Webhooks";
import WebhookDeliveries from "./pages/WebhookDeliveries";
import TykConnections from "./pages/TykConnections";
import TykConnectionForm from "./pages/TykConnectionForm";
import MCPServers from "./pages/MCPServers";
import MCPServerDetail from "./pages/MCPServerDetail";
import MCPServerRegister from "./pages/MCPServerRegister";
import MCPCredentials from "./pages/MCPCredentials";

import SubmissionReviewQueue from "./pages/SubmissionReviewQueue";
import SubmissionReview from "./pages/SubmissionReview";
import AttestationTemplates from "./pages/AttestationTemplates";

import Roles from "./pages/roles/Roles";
import Workspaces from "./pages/workspaces/Workspaces";
import WorkspaceDetail from "./pages/workspaces/WorkspaceDetail";
import WorkspaceForm from "./pages/workspaces/WorkspaceForm";
import Projects from "./pages/projects/Projects";
import ProjectDetail from "./pages/projects/ProjectDetail";
import ProjectWizard from "./pages/projects/ProjectWizard";
import ProjectSettings from "./pages/projects/ProjectSettings";
import ProjectsAccessGate from "./components/projects/ProjectsAccessGate";
import RoleDetail from "./components/roles/RoleDetail";
import RoleForm from "./components/roles/RoleForm";

import { P, FULL_ADMIN, hasPluginGrant } from "./rbac/permissions";

/**
 * Edit forms live at "<resource>/edit/:id", but "<resource>/:id/edit" is the
 * shape people (and older links) guess, and it used to render a blank page.
 * These descriptors forward it to the real route.
 */
const EditRedirect = ({ to }) => {
  const { id } = useParams();
  return <Navigate to={`/admin/${to}/${id}`} replace />;
};

/**
 * Admin route descriptors: { path | index, element, permission? }.
 * `permission` is the catalogue permission the page needs; list/detail pages
 * need read, new/edit forms need write. AdminRoutes.js wraps each element in
 * RequirePermission, which renders a denial panel instead of a blank page.
 */
const mainAdminRoutes = [
  { index: true, element: <Overview /> },
  { path: "dash", element: <Dashboard />, permission: P.ANALYTICS_READ },
  { path: "dashboard", element: <Dashboard />, permission: P.ANALYTICS_READ },
  { path: "spend-anomalies", element: <SpendAnomalies />, permission: P.SPEND_ANOMALIES_READ },
  // The link in spend anomaly events and admin notifications.
  { path: "spend-anomalies/:id", element: <AnomalyLinkRedirect />, permission: P.SPEND_ANOMALIES_READ },
  { path: "branding", element: <BrandingSettings />, permission: P.BRANDING_WRITE },
  // Full administrators only, as the rate-limit settings API.
  { path: "rate-limiting", element: <RateLimitingSettings />, permission: FULL_ADMIN },
  { path: "retention", element: <RetentionSettings />, permission: FULL_ADMIN },
  // Owner only: ownership is a role, not a permission.
  { path: "license", element: <RequireOwner><License /></RequireOwner> },
  { path: "users", element: <Users />, permission: P.USERS_READ },
  { path: "users/:id", element: <UserDetails />, permission: P.USERS_READ },
  { path: "users/:id/chat-log/:sessionId", element: <UserMessageLog />, permission: P.CHAT_HISTORY_READ },
  { path: "users/edit/:id", element: <UserForm />, permission: P.USERS_WRITE },
  { path: "users/new", element: <UserForm />, permission: P.USERS_WRITE },
  { path: "identity-budgets", element: <IdentityBudgets />, permission: [P.USERS_READ, P.AGENT_TYPES_READ] },

  { path: "llms", element: <LLMList />, permission: P.LLMS_READ },
  { path: "llms/:id", element: <LLMDetails />, permission: P.LLMS_READ },
  { path: "llms/:id/models", element: <LLMModelDetails />, permission: P.LLMS_READ },
  { path: "llms/edit/:id", element: <LLMForm />, permission: P.LLMS_WRITE },
  { path: "llms/:id/edit", element: <EditRedirect to="llms/edit" /> },
  { path: "llms/new", element: <LLMForm />, permission: P.LLMS_WRITE },

  { path: "llm-settings", element: <LLMSettingsList />, permission: P.LLM_SETTINGS_READ },
  { path: "llm-settings/:id", element: <LLMSettingsDetails />, permission: P.LLM_SETTINGS_READ },
  { path: "llm-settings/edit/:id", element: <LLMSettingsForm />, permission: P.LLM_SETTINGS_WRITE },
  { path: "llm-settings/new", element: <LLMSettingsForm />, permission: P.LLM_SETTINGS_WRITE },

  // Plugin pages: the list needs plugins:read; a plugin's configuration page
  // is also open to whoever holds a grant on that plugin (plugins:execute or
  // plugin:<key>:read), so the route admits any plugin grant and the API
  // decides per plugin.
  {
    path: "plugins/*",
    element: <PluginsPage />,
    permission: { test: (access) => access.can(P.PLUGINS_READ) || hasPluginGrant(access.permissions), label: P.PLUGINS_READ },
  },

  { path: "marketplace", element: <Marketplace />, permission: P.MARKETPLACE_READ },
  { path: "marketplace-settings", element: <MarketplaceSettings />, permission: P.MARKETPLACE_WRITE },

  { path: "model-prices", element: <ModelPriceList />, permission: P.MODEL_PRICES_READ },
  { path: "embedders", element: <EmbedderList />, permission: P.EMBEDDERS_READ },
  { path: "embedders/new", element: <EmbedderForm />, permission: P.EMBEDDERS_WRITE },
  { path: "embedders/edit/:id", element: <EmbedderForm />, permission: P.EMBEDDERS_WRITE },
  { path: "embedders/:id/edit", element: <EditRedirect to="embedders/edit" /> },
  { path: "embedders/:id", element: <EmbedderDetails />, permission: P.EMBEDDERS_READ },
  { path: "model-prices/:id", element: <ModelPriceDetail />, permission: P.MODEL_PRICES_READ },
  { path: "model-prices/edit/:id", element: <ModelPriceForm />, permission: P.MODEL_PRICES_WRITE },
  { path: "model-prices/new", element: <ModelPriceForm />, permission: P.MODEL_PRICES_WRITE },

  { path: "datasources", element: <DatasourceList />, permission: P.DATASOURCES_READ },
  { path: "datasources/:id", element: <DatasourceDetails />, permission: P.DATASOURCES_READ },
  { path: "datasources/edit/:id", element: <DatasourceForm />, permission: P.DATASOURCES_WRITE },
  { path: "datasources/:id/edit", element: <EditRedirect to="datasources/edit" /> },
  { path: "datasources/new", element: <DatasourceForm />, permission: P.DATASOURCES_WRITE },

  { path: "tools", element: <ToolList />, permission: P.TOOLS_READ },
  { path: "tools/:id", element: <ToolDetails />, permission: P.TOOLS_READ },
  { path: "tools/edit/:id", element: <ToolForm />, permission: P.TOOLS_WRITE },
  { path: "tools/:id/edit", element: <EditRedirect to="tools/edit" /> },
  { path: "tools/new", element: <ToolForm />, permission: P.TOOLS_WRITE },

  { path: "apps", element: <AppList />, permission: P.APPS_READ },
  { path: "apps/:id", element: <AppDetails />, permission: P.APPS_READ },
  { path: "apps/edit/:id", element: <AppForm />, permission: P.APPS_WRITE },
  { path: "apps/:id/edit", element: <EditRedirect to="apps/edit" /> },
  { path: "apps/new", element: <AppForm />, permission: P.APPS_WRITE },

  // Agent identities: agent Apps (TAS-118), not the Managed Agents plugin
  // feature under agents/.
  { path: "agent-identities", element: <AgentIdentities />, permission: P.APPS_READ },
  { path: "agent-identities/new", element: <AppForm key="agent" kind="agent" />, permission: P.APPS_WRITE },
  { path: "agent-identities/:id", element: <AgentIdentityDetail />, permission: P.APPS_READ },

  { path: "edge-gateways/*", element: <EdgeGatewaysPage />, permission: P.EDGES_READ },

  { path: "agents", element: <AgentList />, permission: P.AGENTS_READ },
  { path: "agents/:id", element: <AgentDetail />, permission: P.AGENTS_READ },
  { path: "agents/edit/:id", element: <AgentForm />, permission: P.AGENTS_WRITE },
  { path: "agents/new", element: <AgentForm />, permission: P.AGENTS_WRITE },

  { path: "chats", element: <ChatList />, permission: P.CHATS_READ },
  { path: "chats/:id", element: <ChatDetails />, permission: P.CHATS_READ },
  { path: "chats/edit/:id", element: <ChatForm />, permission: P.CHATS_WRITE },
  { path: "chats/new", element: <ChatForm />, permission: P.CHATS_WRITE },

  { path: "secrets", element: <Secrets />, permission: P.SECRETS_READ },
  { path: "secrets/:id", element: <SecretDetails />, permission: P.SECRETS_READ },
  { path: "secrets/edit/:id", element: <SecretForm />, permission: P.SECRETS_WRITE },
  { path: "secrets/new", element: <SecretForm />, permission: P.SECRETS_WRITE },

  { path: "filters", element: <FilterList />, permission: P.FILTERS_READ },
  { path: "filters/:id", element: <FilterDetails />, permission: P.FILTERS_READ },
  { path: "filters/edit/:id", element: <FilterForm />, permission: P.FILTERS_WRITE },
  { path: "filters/new", element: <FilterForm />, permission: P.FILTERS_WRITE },

  { path: "compliance", element: <ComplianceOverview />, permission: P.COMPLIANCE_READ },
  { path: "audit", element: <AuditTrail />, permission: P.AUDIT_READ },
  // Sessions of coding agents (TAS-83), in both editions.
  { path: "coding-sessions", element: <CodingSessions />, permission: P.ANALYTICS_READ },
  { path: "coding-sessions/:id", element: <CodingSessionDetail />, permission: P.ANALYTICS_READ },
  { path: "context-cost", element: <ContextCost />, permission: P.ANALYTICS_READ },
  { path: "what-if", element: <WhatIfRuns />, permission: P.ANALYTICS_READ },
  { path: "what-if/:id", element: <WhatIfRun />, permission: P.ANALYTICS_READ },
  { path: "developer-costs", element: <DeveloperCosts />, permission: P.VENDOR_USAGE_READ },
  { path: "vendor-usage", element: <VendorUsage />, permission: P.VENDOR_USAGE_READ },
  { path: "bypass-findings", element: <BypassFindings />, permission: P.VENDOR_USAGE_READ },
  { path: "agent-types", element: <AgentTypes />, permission: P.AGENT_TYPES_READ },
  { path: "agent-policies", element: <AgentPolicies />, permission: P.POLICY_PACKS_READ },
  { path: "agent-policies/:id", element: <AgentPolicyDetail />, permission: P.POLICY_PACKS_READ },
  { path: "agent-policies/:id/edit", element: <AgentPolicyEditor />, permission: P.POLICY_PACKS_PUBLISH },
  { path: "policy-status", element: <PolicyStatus />, permission: P.POLICY_PACKS_READ },
  { path: "tool-decisions", element: <ToolDecisions />, permission: P.TOOL_DECISIONS_READ },
  { path: "integrity-alerts", element: <IntegrityAlerts />, permission: P.AGENT_INTEGRITY_READ },
  { path: "integrity-alerts/:id", element: <IntegrityAlertDetail />, permission: P.AGENT_INTEGRITY_READ },
  // Agent Call Tracing (Enterprise). Always registered: a CE deep link shows the badge.
  { path: "agent-sessions", element: <AgentSessions />, permission: P.TRACES_READ },
  { path: "agent-sessions/:sessionId", element: <AgentSessionDetail />, permission: P.TRACES_READ },
  // Webhooks (Enterprise only; pages self-gate via /webhooks/status)
  { path: "webhooks", element: <Webhooks />, permission: P.WEBHOOKS_READ },
  { path: "webhooks/deliveries", element: <WebhookDeliveries />, permission: P.WEBHOOKS_READ },
  // Tyk Dashboard MCP integration (Enterprise only; page self-gates via /tyk-mcp/status)
  { path: "tyk-connections", element: <TykConnections />, permission: P.TYK_CONNECTIONS_READ },
  { path: "tyk-connections/new", element: <TykConnectionForm />, permission: P.TYK_CONNECTIONS_WRITE },
  { path: "tyk-connections/edit/:id", element: <TykConnectionForm />, permission: P.TYK_CONNECTIONS_WRITE },
  // A connection has no read-only detail page: its id URL opens the form.
  { path: "tyk-connections/:id", element: <EditRedirect to="tyk-connections/edit" /> },
  { path: "tyk-connections/:id/edit", element: <EditRedirect to="tyk-connections/edit" /> },
  { path: "mcp-servers", element: <MCPServers />, permission: P.MCP_SERVERS_READ },
  { path: "mcp-servers/register", element: <MCPServerRegister />, permission: P.MCP_SERVERS_EXECUTE },
  { path: "mcp-servers/:id", element: <MCPServerDetail />, permission: P.MCP_SERVERS_READ },
  { path: "mcp-credentials", element: <MCPCredentials />, permission: P.MCP_CREDENTIALS_READ },

  { path: "submissions", element: <SubmissionReviewQueue />, permission: P.SUBMISSIONS_READ },
  { path: "submissions/:id", element: <SubmissionReview />, permission: P.SUBMISSIONS_READ },
  { path: "attestation-templates", element: <AttestationTemplates />, permission: P.ATTESTATION_TEMPLATES_READ },

  // Governed metadata (Enterprise only; pages self-gate via /metadata/available)
  { path: "metadata/schemas", element: <MetadataSchemas />, permission: P.METADATA_READ },
  { path: "metadata/schemas/new", element: <MetadataSchemaForm />, permission: P.METADATA_WRITE },
  { path: "metadata/schemas/edit/:id", element: <MetadataSchemaForm />, permission: P.METADATA_WRITE },
  { path: "metadata/vocabularies", element: <MetadataVocabularies />, permission: P.METADATA_READ },
  { path: "metadata/coverage", element: <MetadataCompliance />, permission: P.METADATA_READ },
  // The page was renamed from "compliance" to "coverage" to match the nav
  // label; the old path keeps working for bookmarks.
  { path: "metadata/compliance", element: <Navigate to="/admin/metadata/coverage" replace /> },
];

// SSO profile routes that will be conditionally rendered based on uiOptions.show_sso_config
const ssoRoutes = [
  { path: "sso-profiles", element: <SSOProfiles />, permission: P.SSO_PROFILES_READ },
  { path: "sso-profiles/new", element: <SSOProfileEditor />, permission: P.SSO_PROFILES_WRITE },
  { path: "sso-profiles/edit/:profileId", element: <SSOProfileEditor />, permission: P.SSO_PROFILES_WRITE },
  { path: "sso-profiles/:profileId", element: <SSOProfileDetails />, permission: P.SSO_PROFILES_READ },
];

// Token authentication (TAS-51; rendered only in the Enterprise Edition).
// Full administrators only, as its API.
const tokenAuthRoutes = [
  { path: "token-authentication", element: <TokenAuthenticationSettings />, permission: FULL_ADMIN },
  // Coding agent sign-in clients (znqr.32), also Enterprise and full administrators.
  { path: "sign-in-clients", element: <SignInClientsSettings />, permission: FULL_ADMIN },
  // The context ledger (TAS-103), also Enterprise and full administrators.
  { path: "context-ledger", element: <ContextLedgerSettings />, permission: FULL_ADMIN },
  { path: "context-ledger/taxonomies", element: <Taxonomies />, permission: FULL_ADMIN },
  { path: "context-ledger/taxonomies/:id", element: <TaxonomyDetail />, permission: FULL_ADMIN },
];

// Group routes that will be conditionally rendered based on features.feature_groups (ENT only)
const groupRoutes = [
  { path: "groups", element: <Groups />, permission: P.GROUPS_READ },
  { path: "groups/:id", element: <GroupDetail />, permission: P.GROUPS_READ },
  { path: "groups/edit/:id", element: <GroupForm />, permission: P.GROUPS_WRITE },
  { path: "groups/new", element: <GroupForm />, permission: P.GROUPS_WRITE },
];

// Catalog routes that will be conditionally rendered based on features.feature_groups (ENT only)
const catalogRoutes = [
  { path: "catalogs/llms", element: <CatalogueList />, permission: P.CATALOGUES_READ },
  { path: "catalogs/llms/:id", element: <CatalogueDetails />, permission: P.CATALOGUES_READ },
  { path: "catalogs/llms/edit/:id", element: <CatalogueForm />, permission: P.CATALOGUES_WRITE },
  { path: "catalogs/llms/new", element: <CatalogueForm />, permission: P.CATALOGUES_WRITE },
  { path: "catalogs/datasources", element: <DataCatalogList />, permission: P.DATA_CATALOGUES_READ },
  { path: "catalogs/datasources/:id", element: <DataCatalogDetail />, permission: P.DATA_CATALOGUES_READ },
  { path: "catalogs/datasources/edit/:id", element: <DataCatalogForm />, permission: P.DATA_CATALOGUES_WRITE },
  { path: "catalogs/datasources/new", element: <DataCatalogForm />, permission: P.DATA_CATALOGUES_WRITE },
  // Data catalogs lived under "catalogs/data" while the other catalog types
  // used their resource name; old links and bookmarks keep working.
  { path: "catalogs/data/*", element: <PrefixRedirect to="catalogs/datasources" /> },
  { path: "catalogs/tools", element: <ToolCatalogueList />, permission: P.TOOL_CATALOGUES_READ },
  { path: "catalogs/tools/:id", element: <ToolCatalogueDetails />, permission: P.TOOL_CATALOGUES_READ },
  { path: "catalogs/tools/edit/:id", element: <ToolCatalogueForm />, permission: P.TOOL_CATALOGUES_WRITE },
  { path: "catalogs/tools/new", element: <ToolCatalogueForm />, permission: P.TOOL_CATALOGUES_WRITE },
];

// Model Router routes (Enterprise only - requires feature_model_router)
const modelRouterRoutes = [
  { path: "model-routers", element: <ModelRouterList />, permission: P.MODEL_ROUTERS_READ },
  { path: "model-routers/:id", element: <ModelRouterDetails />, permission: P.MODEL_ROUTERS_READ },
  { path: "model-routers/edit/:id", element: <ModelRouterForm />, permission: P.MODEL_ROUTERS_WRITE },
  { path: "model-routers/:id/edit", element: <EditRedirect to="model-routers/edit" /> },
  { path: "model-routers/new", element: <ModelRouterForm />, permission: P.MODEL_ROUTERS_WRITE },
];

// Role routes (Enterprise only; the pages show an upgrade prompt in CE)
const roleRoutes = [
  { path: "roles", element: <Roles />, permission: P.ROLES_READ },
  { path: "roles/:id", element: <RoleDetail />, permission: P.ROLES_READ },
  { path: "roles/edit/:id", element: <RoleForm />, permission: P.ROLES_WRITE },
  { path: "roles/new", element: <RoleForm />, permission: P.ROLES_WRITE },
];

// Workspaces (Enterprise). Always rendered, like roleRoutes: in Community
// Edition the page shows the upgrade prompt on the API's 402.
const workspaceRoutes = [
  { path: "workspaces", element: <Workspaces />, permission: P.WORKSPACES_READ },
  { path: "workspaces/new", element: <WorkspaceForm />, permission: P.WORKSPACES_WRITE },
  { path: "workspaces/edit/:id", element: <WorkspaceForm />, permission: P.WORKSPACES_WRITE },
  { path: "workspaces/:id", element: <WorkspaceDetail />, permission: P.WORKSPACES_READ },
];

// Projects (Enterprise). Always rendered: in Community Edition the pages show
// the upgrade prompt on the API's 402. Guarded by ProjectsAccessGate, not a
// permission: Project Leads and Coordinators hold no projects permission but
// open their own projects. Creating one needs projects write.
const projectRoutes = [
  { path: "projects", element: <ProjectsAccessGate><Projects /></ProjectsAccessGate> },
  { path: "projects/new", element: <ProjectWizard />, permission: P.PROJECTS_WRITE },
  { path: "projects/:id", element: <ProjectsAccessGate><ProjectDetail /></ProjectsAccessGate> },
  // Settings > Projects is global configuration: projects read granted
  // globally, as its API (a Workspace grant or a project role is not enough).
  {
    path: "project-settings",
    element: <ProjectSettings />,
    permission: { test: (access) => access.can(P.PROJECTS_READ), label: P.PROJECTS_READ },
  },
];

// Semantic Router routes (Enterprise only - requires feature_semantic_router)
const semanticRouterRoutes = [
  { path: "semantic-routers", element: <SemanticRouterList />, permission: P.SEMANTIC_ROUTERS_READ },
  { path: "semantic-routers/:id", element: <SemanticRouterDetails />, permission: P.SEMANTIC_ROUTERS_READ },
  { path: "semantic-routers/edit/:id", element: <SemanticRouterForm />, permission: P.SEMANTIC_ROUTERS_WRITE },
  { path: "semantic-routers/:id/edit", element: <EditRedirect to="semantic-routers/edit" /> },
  { path: "semantic-routers/new", element: <SemanticRouterForm />, permission: P.SEMANTIC_ROUTERS_WRITE },
];

export { mainAdminRoutes, ssoRoutes, groupRoutes, catalogRoutes, modelRouterRoutes, semanticRouterRoutes, roleRoutes, workspaceRoutes, projectRoutes, tokenAuthRoutes };
export default mainAdminRoutes;
