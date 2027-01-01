import { defineConfig } from 'vitepress'

// https://vitepress.dev/reference/site-config
export default defineConfig({
  // Set base path conditionally
  base: process.env.NODE_ENV === 'production' ? '/ai-studio/' : '/',
  // Output to dist folder for Go embed (avoids .vitepress dot-prefix issue)
  outDir: 'dist',
  title: "Tyk AI Studio",
  description: "Tyk AI Studio - Accelerate AI innovation without sacrificing control",
  ignoreDeadLinks: true,
  appearance: 'force-dark', // Force dark mode
  themeConfig: {
    // https://vitepress.dev/reference/default-theme-config
    logo: '/logo.png',
    nav: [
      { text: 'Quickstart', link: '/docs/deployment-docker' }
    ],

    // Feature PRs do not edit this sidebar: parallel PRs adding pages here
    // conflict. A new page is linked from a related page in its own PR, and
    // added here by a separate PR whose only task is the sidebar.
    sidebar: [
      {
        text: 'Introduction',
        items: [
          { text: 'Overview', link: '/' }, // Assuming index.md is the overview
          { text: 'Quickstart', link: '/docs/quickstart' },
          { text: 'Architecture Overview', link: '/docs/architecture' },
          { text: 'Reference Architecture', link: '/docs/reference-architecture' },
          { text: 'Core Concepts', link: '/docs/core-concepts' } // New
        ]
      },
      {
        text: 'Getting Started',
        items: [
          { text: 'Docker Compose', link: '/docs/deployment-docker' },
          { text: 'Kubernetes / Helm', link: '/docs/deployment-helm-k8s' },
          { text: 'Bare Metal / VM', link: '/docs/deployment-packages' },
          { text: 'Active-Active (Two Sites)', link: '/docs/deployment-active-active' },
          { text: 'FIPS 140-3 (Enterprise)', link: '/docs/fips' },
          { text: 'Outbound Proxy', link: '/docs/deployment-outbound-proxy' },
          { text: 'Initial Configuration', link: '/docs/configuration' }
        ]
      },
      {
        text: 'Core Features',
        items: [
          { text: 'AI Gateway', link: '/docs/proxy' }, // Renamed from Proxy & API Gateway
          { text: 'AI Portal', link: '/docs/ai-portal' }, // New
          { text: 'Chat Interface', link: '/docs/chat-interface' }, // Moved up
          { text: 'LLM Management', link: '/docs/llm-management' },
          { text: 'Decision Models', link: '/docs/decision-models' },
          { text: 'Model Router (Enterprise)', link: '/docs/model-router' }, // Enterprise model routing
          { text: 'Semantic Router (Enterprise)', link: '/docs/semantic-router' }, // Enterprise semantic routing
          { text: 'Tools & Extensibility', link: '/docs/tools' },
          { text: 'Data Sources & RAG', link: '/docs/datasources-rag' },
          { text: 'Embedders', link: '/docs/embedders' },
          { text: 'Filters & Policies', link: '/docs/filters' },
          { text: 'Guardrails', link: '/docs/guardrails' },
          { text: 'Wolf Defender guardrail', link: '/docs/guardrails-wolf-defender' },
          { text: 'Prompt Compressor', link: '/docs/prompt-compressor' } // Community plugin, edge gateways
        ]
      },
      {
        text: 'Administration',
        items: [
          { text: 'User Management & RBAC', link: '/docs/user-management' }, // New (merge users, groups)
          { text: 'SSO Integration', link: '/docs/sso' }, // New
          { text: 'Secrets Management', link: '/docs/secrets' }, // Keep secrets
          { text: 'Budget Control', link: '/docs/budgeting' }, // New
          { text: 'A Cheaper Model When a Budget Is Used Up (Enterprise)', link: '/docs/budget-cheaper-model' }, // TAS-115
          { text: 'Projects (Enterprise)', link: '/docs/projects-admin' }, // Billable budget codes: administrator guide (TAS-78/79/80)
          { text: 'Projects for Members (Enterprise)', link: '/docs/projects-members' }, // Invites, project keys, personal key, X-Tyk-Project (TAS-79)
          { text: 'How Spend Is Attributed', link: '/docs/spend-attribution' }, // Teams and projects (TAS-80)
          { text: 'Rate Limiting', link: '/docs/rate-limiting' }, // Built-in, Microgateways (TAS-50)
          { text: 'Token Authentication (Enterprise)', link: '/docs/token-authentication' }, // OAuth2 client-credentials JWTs on Microgateways (TAS-51)
          { text: 'Migrating from the OAuth2 Plugin', link: '/docs/token-authentication-migration' }, // Deprecated OAuth2 Client Credentials plugin 1.3.x
          { text: 'License & Quotas (Enterprise)', link: '/docs/license' }, // License page, limits, App quota
          { text: 'Analytics & Monitoring', link: '/docs/analytics' }, // New (replace dashboard)
          { text: 'LLM Performance', link: '/docs/llm-performance' }, // Speed and errors per LLM and model (TAS-135)
          { text: 'Spend Anomaly Detection', link: '/docs/spend-anomalies' }, // Baseline-relative spend alerts (TAS-64)
          { text: 'Spend Anomaly Events', link: '/docs/spend-anomaly-events' }, // cost.anomaly.* events and notifications (TAS-64)
          { text: 'Compliance Events', link: '/docs/compliance-events' }, // v2.1
          { text: 'Governed Metadata (Enterprise)', link: '/docs/governed-metadata' }, // v2.2
          { text: 'Audit Trail (Enterprise)', link: '/docs/audit-trail' }, // Management API audit log
          { text: 'Agent Call Tracing (Enterprise)', link: '/docs/agent-tracing' }, // Sessions, turns and span trees from gateway traffic
          { text: 'Observability', link: '/docs/observability' }, // Gateway metrics and tracing
          { text: 'Webhooks (Enterprise)', link: '/docs/webhooks' }, // Outbound event delivery
          { text: 'Roles and Permissions (Enterprise)', link: '/docs/rbac' }, // Fine-grained RBAC
          { text: 'Workspaces (Enterprise)', link: '/docs/workspaces' }, // Scoped roles, service-account Operator recipe
          { text: 'Declarative Management', link: '/docs/declarative-management' }, // external_id, apply by PUT (Operator, Terraform, GitOps)
          { text: 'Notifications', link: '/docs/notifications' }, // New
          { text: 'Edge Gateways (Enterprise)', link: '/docs/edge-gateways' }, // Enterprise hub-spoke management
          { text: 'Tyk Dashboard MCP Integration (Enterprise)', link: '/docs/tyk-mcp-integration' }, // MCP proxies as portal assets, keys, registration
          { text: 'Tyk Gateway (OSS) MCP Connections (Enterprise)', link: '/docs/tyk-oss-gateway-mcp' } // Same, against open-source gateways without a Dashboard
          // Removed: apps, model-prices, call-settings (to be merged)
        ]
      },
      {
        text: 'Agents & Coding Tools',
        items: [
          { text: 'Agent Identity', link: '/docs/agent-identity' }, // Agents, verified users, assurance levels (TAS-84)
          { text: 'Workload Identity with SPIFFE (Enterprise)', link: '/docs/workload-identity' }, // SVIDs instead of stored keys (TAS-123)
          { text: 'Workload Authorization Grants (Enterprise, preview)', link: '/docs/workload-authorization-grants' }, // A platform's signed grant instead of a stored key (TAS-154)
          { text: 'MCP OAuth', link: '/docs/mcp-oauth' }, // OAuth for MCP clients, ID-JAG, client metadata URLs
          { text: 'Coding Agents', link: '/docs/coding-agents' }, // Recognized agents and their sessions (TAS-99)
          { text: 'Agent Traces and Coding Sessions', link: '/docs/agent-traces-and-coding-sessions' }, // When to use which, and the links between them (TAS-156)
          { text: 'Set Up a Coding Agent from the Portal', link: '/docs/coding-agent-setup' }, // TAS-101
          { text: 'Sign In from Coding Tools (Enterprise)', link: '/docs/coding-agent-sign-in' }, // TAS-122
          { text: 'Install tyk-ai', link: '/docs/tyk-ai-install' }, // Sign-in helper; the Portal links this page
          { text: 'Coding Agent Policies', link: '/docs/coding-agent-policies' }, // TAS-100, TAS-102
          { text: 'GitHub Copilot', link: '/docs/coding-agent-copilot' }, // TAS-117
          { text: 'Gemini CLI', link: '/docs/coding-agent-gemini-cli' }, // TAS-117
          { text: 'Integrity Alerts (Enterprise)', link: '/docs/coding-agent-integrity-alerts' }, // TAS-110, TAS-111
          { text: 'Tool Rules (Enterprise)', link: '/docs/coding-agent-tool-rules' }, // TAS-109
          { text: "Tool Rules on Developers' Machines (Enterprise)", link: '/docs/coding-agent-tool-rules-machines' }, // TAS-109
          { text: 'Vendor Usage (Enterprise)', link: '/docs/coding-agent-vendor-usage' }, // TAS-112
          { text: 'Bypass Findings (Enterprise)', link: '/docs/coding-agent-bypass-findings' }, // TAS-112
          { text: 'Context Ledger (Enterprise)', link: '/docs/context-ledger' }, // TAS-103
          { text: 'Taxonomies and Classifier Model (Enterprise)', link: '/docs/context-ledger-taxonomies' }, // TAS-104
          { text: 'Context Cost and Insights (Enterprise)', link: '/docs/coding-agent-context-cost' }, // TAS-105, TAS-106
          { text: 'Developer Costs (Enterprise)', link: '/docs/coding-agent-developer-costs' }, // TAS-116
          { text: 'Cost by Repository', link: '/docs/coding-agent-repository-cost' }, // TAS-114
          { text: 'Spend Caps per Coding Session (Enterprise)', link: '/docs/coding-agent-session-caps' } // TAS-115
        ]
      },
      {
        text: 'Plugins & Extensions',
        items: [
          { text: 'Overview', link: '/docs/plugins-overview' },
          { text: 'Microgateway Plugins', link: '/docs/plugins-microgateway' },
          { text: 'AI Studio UI Plugins', link: '/docs/plugins-studio-ui' },
          { text: 'AI Studio Agent Plugins', link: '/docs/plugins-studio-agent' },
          { text: 'Manifests & Permissions', link: '/docs/plugins-manifests' },
          { text: 'Deployment Options', link: '/docs/plugins-deployment' },
          { text: 'Security Model', link: '/docs/plugins-security' },
          { text: 'Resource Provider Plugins', link: '/docs/plugins-resource-types' },
          { text: 'SDK Reference', link: '/docs/plugins-sdk' },
          { text: 'SDK Changes in v2.1', link: '/docs/plugins-sdk-changes-v2.1' },
          { text: 'Service API Reference', link: '/docs/plugins-service-api' }
        ]
      }
    ],

    search: {
      provider: 'local'
    },

    footer: {
      message: 'Accelerating AI innovation with Tyk AI Studio.',
      copyright: 'Copyright 2025 Tyk Technologies'
    }
  },
  vite: {
    server: {
      fs: {
        // Allow serving files from one level up to include workspace root node_modules
        allow: ['/Users/leonidbugaev/go/src/']
      }
    }
  },
  srcExclude: ['**/themes/**']
})
