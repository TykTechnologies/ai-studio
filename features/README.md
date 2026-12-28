# Midsommar Feature Specifications

This directory contains detailed specifications for Midsommar's core features. Each specification provides comprehensive documentation about the feature's architecture, implementation, and functionality.

## System Architecture Overview

Midsommar is designed as a modular, service-oriented platform that provides secure, controlled access to Large Language Models (LLMs) and external tools. The system architecture integrates multiple components that work together to deliver a comprehensive AI interaction platform.

### Core Components and Relationships

```mermaid
graph TD
    User[User/Client] --> API[API Layer]
    API --> Auth[User Management & RBAC]
    API --> Proxy[LLM Proxy]
    API --> ChatSession[Chat Session]
    API --> ToolSystem[Tool System]
    
    Proxy --> Filters[Filters]
    Proxy --> LLMManagement[LLM Management]
    Proxy --> Budget[Budget Control]
    
    LLMManagement --> Pricing[Model Pricing]
    LLMManagement --> Secrets[Secrets Management]
    
    ChatSession --> Proxy
    ChatSession --> ToolSystem
    
    ToolSystem --> Secrets
    ToolSystem --> ExternalAPIs[External APIs]
    
    Budget --> Notifications[Notifications]
    Auth --> Notifications
```

### Key Integration Points

1. **Central Authentication & Authorization**: The User Management & RBAC system serves as the foundation for all access control, determining which users can access which features, tools, and LLMs.

2. **LLM Request Flow**: Client requests flow through the API layer to the Proxy, which applies Filters for policy enforcement, checks Budget constraints, and routes to the appropriate LLM provider configured in the LLM Management system.

3. **Tool Execution Pipeline**: The Tool System integrates with Chat Sessions to enable LLMs to interact with external services, using Secrets Management for secure authentication and applying privacy controls consistent with LLM configurations.

4. **Cost Management Chain**: The Model Pricing system tracks usage costs, which feed into the Budget Control system to enforce spending limits, which in turn triggers Notifications when thresholds are reached.

5. **Security Layers**: Multiple security mechanisms work together, including RBAC for access control, Secrets Management for credential security, Filters for content policy enforcement, and privacy scoring to ensure appropriate data handling.

### Cross-Cutting Concerns

- **Analytics**: Usage data is collected across LLM interactions, tool calls, and user activities to provide insights and reporting.
- **Admin UI**: A comprehensive administration interface allows configuration of all system components.
- **API Layer**: RESTful endpoints provide programmatic access to all platform capabilities.
- **Database**: Persistent storage for all configuration, user data, and usage records.

Each feature specification below provides detailed documentation on the individual components that make up this integrated architecture.

## Available Specifications

### [AI Portal](AIPortal.md)
- End-user portal for discovering resources and building apps
- App gallery, resource browser and chat interface
- App endpoint documentation (Main Ingress and per-LLM endpoints)

### [Asset Catalog (Enterprise plugin)](AssetCatalog.md)
- Runtime-defined asset types for agents, prompts, skills, guardrails and other non-gateway assets
- Ownership roles, versioning with lineage, relationships and lifecycle tags
- Community submissions via the platform Submission form
- Access-request workflow with in-Studio notifications and event publishing
- Platform extensions: plugin submissions, `CreateNotification` and `RegisterResourceTypes` RPCs, admin RPC caller identity

### [Community Submissions (UGC)](UGC.md)
- Portal users submit Data Sources, Tools and plugin resource instances for review
- Draft → submitted → in review → approved / rejected / changes requested
- Attestations, privacy suggestions, catalogue assignment and versioned updates

### [Analytics System](Analytics.md)
- Comprehensive usage tracking and cost calculation
- Data aggregation for LLM interactions and tool calls
- Budget monitoring and consumption tracking
- Proxy logging for debugging and auditing
- API exposure for analytics data retrieval
- Asynchronous processing for performance
- Dashboard visualization for administrators and developers

### [LLM Performance Analytics](LLMPerformance.md)
- Time to first token, output speed and errors per LLM and model, for the embedded gateway and hub-managed Microgateways
- Where a slow request lost its time: in the gateway or at the provider
- Router target view (Enterprise)

### [Spend Anomalies](SpendAnomalies.md)
- Hourly, daily and early-signal detection of abnormal LLM spend per App, Team (Enterprise), LLM and organisation (median/MAD baseline, org-scaled floors)
- Root-cause contributors, grouping of parent scopes, acknowledge / resolve / mark expected and scheduled mutes
- `cost.anomaly.*` events through a transactional outbox to notifications, audit, webhooks (Enterprise) and plugins
- Behind `SPEND_ANOMALIES_ENABLED` until all three stories land

### [Audit Trail](AuditTrail.md) (Enterprise)
- Append-only record of every management API action: actor, IP, action, resource, status
- Field-level diffs for updates, full final state for deletes, secret redaction
- Login, logout, SSO and failed authentication events
- Database and/or file storage with configurable retention
- Filtered query, summary, per-object history and CSV/JSON export API
- Admin UI page under Governance

### [Webhooks](Webhooks.md) (Enterprise)
- Push event-bus events (`system.*` CRUD, plugin topics) to external HTTPS endpoints
- Administrator approval of every target URL; internal addresses blocked by default
- Preset or custom JSON payload templates with secret redaction
- HMAC-signed deliveries, retries with backoff, dead-letter queue and replay
- Searchable, exportable delivery log; audit trail, RBAC and notification integration
- Admin UI pages under Governance → Webhooks

### [Plugin Marketplace: update detection and upgrades](PluginMarketplace.md)
- Installed OCI plugins are linked back to their marketplace entry from their command, with no install-time bookkeeping
- Semver update detection after every marketplace sync; version and "Update" chip on the Plugins page
- In-place upgrade that keeps the plugin row, configuration and all ID-keyed data
- New scopes must be approved, removed scopes are dropped; failed starts roll back to the previous version
- Version picker (including rollback to older versions) and the version's changelog in the upgrade dialog
- Edge gateways reload the upgraded plugin on the next configuration push

### [Tyk Dashboard MCP Integration](TykMCPIntegration.md) (Enterprise)
- Import Tyk-managed MCP proxies from one or more Dashboards and publish them to the portal as an asset class
- Three connection trust modes (`catalogue`, `broker`, `full`) narrowed by a capability probe; MDCB and gateway-tag awareness
- Policy bundles pinned per server; Studio-minted Tyk keys per App per connection, shown once, kept in step with the bundles (automatic narrowing, approved widening), external policies preserved
- Registration wizard (remote MCP and REST-to-MCP) with dry run, push with conflict detection and secret splice, minimal policy creator
- Community MCP server submissions with two-phase approval, handoff packages for platform-owned Dashboards and linking
- Credential ledger, access report, audit trail, RBAC (`tyk-connections`, `mcp-servers`, `mcp-credentials`)

### [Tyk MCP Analytics](TykMCPAnalytics.md) (Enterprise)
- Tyk Pump delivers the Gateway's MCP analytics records to `POST /api/v1/ingest/tyk-analytics`, authenticated by a per-connection ingest token (stored hashed)
- Records resolved to MCP servers on the token's connection and attributed to Apps by key hash or alias; no keys, bodies or IPs stored
- Calls, error rates, p50/p95 latency, per-tool and per-App statistics for admins; MCP usage of their own Apps for portal users

### [Multi-replica control plane](ClusterControlPlane.md)
- Several AI Studio replicas serving one database, with edges connected to any of them
- Durable configuration pushes (`push_operations`, `edge_push_commands`) with per-edge results
- Fan-out events across replicas (`cluster_events`) and a leader lease for singleton jobs
- Replica registry (`cluster_nodes`), schema-version checks and the cluster status feedback

### [Active-active control planes and edge resilience](ActiveActive.md)
- Two control-plane sites on one replicated PostgreSQL; either site can be lost
- Studio follows a database failover without a restart
- Edges fail over between control endpoints and can start from their last applied snapshot
- Hashed credential sync to edges (full sync is Enterprise)
- Builds on the multi-replica control plane

### [Budget Control](Budgeting.md)
- Monthly spending caps for apps and LLMs
- Real-time usage tracking and blocking
- Proactive alerts at usage thresholds
- Caching mechanism for performance
- Integration with notification system
- Analytics and reporting
- UI components for budget management

### [Team Budgets](TeamBudgets.md) (Enterprise)
- Team cost reporting across Apps, edges and chat
- Team budget ceiling (alert only or blocking) and allocation pool for new Apps
- Budget team per user, attribution stamped on Apps and spend
- Threshold alerts, webhook events and audit records; edge enforcement via the budget sync

### [Projects](Projects.md) (Enterprise)
- Billable budget codes with their own assets, members, keys and budget
- Invite to join: a pre-approved member App and key per membership
- Personal keys with `X-Tyk-Project`; project ceilings and member allocations, on Studio and edges
- Governance views and chargeback exports; spend stamped with project and budget code

### [Rate Limiting](RateLimiting.md)
- Per-LLM rules on requests, tokens and concurrent requests, enforced by Microgateways (not the embedded gateway)
- Counters by App, App owner, API key, LLM or requested model, in memory or a shared Redis per namespace
- Rules in the LLM Editor, storage on Settings > Rate limiting; delivered in the config snapshot
- One-time import of the Rate Limiter plugin's rules on upgrade

### [Token Authentication](TokenAuth.md) (Enterprise)
- OAuth2 client-credentials access tokens (JWTs) from external identity providers on Microgateways (not the embedded gateway)
- Token issuers, validation defaults, auto-provisioning and template mappings on Settings > Token authentication
- Per-endpoint switch on LLMs, tools, datasources, routers and plugin endpoints; one client bound to one App
- Binding table pushed to edges with revocation in about 1 s; replaces the deprecated OAuth2 Client Credentials plugin

### [Agent Identity](AgentIdentity.md)
- One identity context per authenticated gateway request: subject, actor, OAuth client, agent and assurance level
- Agents are Apps of kind `agent`, with identity bindings, suspend and revoke
- Identity requirements on LLMs and data sources, and delegation limited to what the user may reach (Enterprise)
- Read by analytics, spans, plugins and access policy; error codes shared with the Agent Identity Contract

### [Coding Agents](CodingAgents.md)
- Detection of coding agents, their versions and their sessions from request headers, in both editions
- Agent type catalog, custom agent types and the order of the sources
- Information only: detection never allows or refuses a call

### [Coding Agent Policies](CodingAgentPolicies.md)
- One policy document for Claude Code and Codex, compiled into each agent's own settings
- Versions, assignments, preview and rollback; setup in the Portal
- Locked sections, files for managed machines and served settings (Enterprise)

### [Context Ledger](ContextLedger.md) (Enterprise)
- What the context of each coding agent call was made of, by category, without storing content
- Recorded on hub-managed Microgateways after the response; a call's rows add up to the vendor's token totals
- Coverage, retention, rollups and archive

### [Context Ledger: Taxonomies and Classifier](ContextLedgerTaxonomies.md) (Enterprise)
- Versioned categories of the context ledger
- An optional decision model that fills the categories an administrator adds

### [Context Cost, Screening Hits, Insights and What-if](ContextCost.md) (Enterprise)
- Cost of a session's context by category and tool, computed from the context ledger
- Screening hits, insights from fixed rules, and what-if calculations

### [Chat Session System](Chat.md)
- Stateful conversation management with LLMs
- Real-time streaming responses via Server-Sent Events
- Dynamic tool and datasource integration
- Persistence of chat history and metadata
- Integration with user management and access control
- Customizable chat behavior through configurations
- Responsive and interactive chat UI

### [Datasource & RAG System](Datastore.md)
- Vector store abstraction for multiple providers
- File management for source documents
- Embedding generation for document chunks
- Data ingestion pipeline for vector databases
- Retrieval Augmented Generation (RAG) capabilities
- Integration with chat sessions for context enhancement
- Admin UI for datasource configuration and management

### [Filters](Filters.md)
- Custom logic to intercept and modify LLM requests
- Policy enforcement for content moderation and data loss prevention
- Request blocking for non-compliant content
- Flexible scripting using Tengo language
- Granular application to LLMs or Chats
- Custom functions for HTTP requests and LLM calls
- Integration with proxy system

### [LLM Management & Configuration](LLM.md)
- Centralized management of LLM providers and models
- Vendor integration (OpenAI, Anthropic, GoogleAI, etc.)
- Model access control with regex patterns
- Parameter tuning with default generation settings
- Security and compliance with privacy scores
- Cost awareness with budget integration
- Activation control for LLM providers
- Admin UI for configuration

### [Governed Metadata (Enterprise)](GovernedMetadata.md)
- Admin-defined metadata schemas, required fields and controlled vocabularies for LLMs, tools and data sources
- Standard validation envelope with advisory or enforced modes, compliance report and audit trail
- Portal- and gateway-visible fields, plugin hooks, management gRPC API and manifest contributions

### [LLM Proxy System](Proxy.md)
- Centralized gateway for LLM provider interactions
- Authentication and authorization enforcement
- Model access control based on configurations
- Policy enforcement through filters
- Budget limit enforcement
- Vendor abstraction for multiple LLM providers
- Analytics and observability for all LLM interactions
- Streaming support for real-time responses

### [Native API Extensions](NativeAPIExtensions.md)
- SDK-specific vendor endpoints on the native `/llm/` routes, declared through `pkg/nativeapi`
- Anthropic Message Batches: create, list, retrieve, cancel, results and delete
- Signed per-App resource IDs, per-item and per-line filters, exactly-once accounting at the batch price
- Node-local resource ledger and background reconciler on Studio and edge gateways

### [Routers](Routers.md) (Enterprise)
- Model Routers (`{router}/{model}`) and Semantic Routers (`{router}/auto`) on the unified ingress, resolved after auth on the edge
- Semantic Routers pick a route from the prompt: keywords, embeddings, optional LLM judge, default route; shadow mode and a test panel
- Granted to Apps and published in LLM catalogues like LLMs; access to the LLMs behind them only through the router
- Routing decision (route, reason, score) in response headers and analytics

### [Embedders](Embedders.md)
- Reusable embedding configurations (linked to an LLM, or standalone with an API-compatibility client) that datasources embed with
- One source for which vendors can embed (the drivers' `ProvidesEmbedder`)
- Datasource `embed_*` API fields kept as a copy-on-write facade; startup migration moves existing settings onto embedders
- Model locked while datasources use it; privacy and delete guards; flattened into the edge snapshot (no proto change)

### [Decision Models](DecisionModels.md)
- Decision ("System One") models as a request kind of LLMs: OpenAI `/v1/decisions` and the System One wire format (new `systemone` vendor: TypeSafe Jev, llama.cpp self-hosts)
- Unified `/v1/decisions` ingress in the OpenAI Decisions schema, translated per vendor through the loopback hop; failover across decision vendors
- Filters/guardrails, plugin request kind and SDK parsing/`CallDecision`, analytics and budgets on hub and edge; `/analytics/decisions` report

### [Model Pricing System](Pricing.md)
- Cost definition for various LLM models
- Accurate tracking of token usage and costs
- Integration with Budget Control and Analytics
- Flexible pricing based on input/output tokens
- Fallback mechanism for undefined prices
- Historical cost recalculation
- Currency management

### [Notifications](Notifications.md)
- Centralized notification management system
- Multi-channel delivery (in-app and email)
- Notification types and delivery methods
- Integration with other services (Budget, Auth)
- Deduplication and tracking
- UI components and frontend architecture
- Testing strategy and future enhancements

### [Secrets Management](Secrets.md)
- Secure storage of sensitive data (passwords, tokens, API keys)
- AES encryption for data at rest
- Environment variable and secret references ($ENV/VAR_NAME, $SECRET/SECRET_NAME)
- CRUD API endpoints with role-based access control
- Integration with multiple services (credentials, tools, LLMs)
- Admin UI for secret management
- Secure deployment configuration

### [FIPS 140-3 Builds](FIPS.md)
- GOFIPS140=v1.0.0 builds, -fips packages and images, fips-verify gate
- Runtime self-report (startup log, /health, edge heartbeats)
- Approved formats written only in FIPS mode, every format read by every build
- Strict-mode testing (make test-fips) and the fips-guard static check

### [Single Sign-On (SSO) Support](SSOSupport.md)
- Multiple identity provider integration (OpenID Connect, SAML, LDAP)
- Profile management with Monaco editor-based UI
- Group mapping between external and internal systems
- Embedded Tyk Identity Broker integration
- Secure authentication flows
- Default login profile configuration
- Admin controls for SSO configuration

### [Tool System](Tools.md)
- External service integration via OpenAPI specifications
- Privacy control with compatibility scoring
- Access management through User and Group systems
- Security with Secrets Management integration
- Extensibility with dependency management
- Organization through tool catalogues
- Documentation integration with file stores
- Filter integration for request validation

### [Universal LLM Client System](UniversalLLMClient.md)
- OpenAI API compatibility layer for non-OpenAI models
- Request translation between different vendor formats
- Response translation to standardized format
- Centralized configuration using LLM management
- Policy enforcement consistent with direct proxy
- Analytics integration for usage tracking
- Vendor abstraction through common interfaces

### [Role-Based Access Control](RBAC.md) (Enterprise)
- Permission catalogue (`resource:action`) shared by the API, navigation and role editor
- Built-in Owner / Administrator / Editor / Viewer / Auditor roles plus custom roles
- Roles bound to users and teams; effective permissions are the union

### [Workspaces](Workspaces.md) (Enterprise)
- Every configurable object belongs to one Workspace; a Default workspace holds everything on upgrade
- Roles bound globally or within a Workspace; aggregators hidden outside it, building blocks read-global
- Landing and move rules, the Workspaces API, and the Operator's service-account recipe

### [External IDs and idempotent apply](ExternalIDs.md)
- Caller-defined stable IDs (`external_id`) next to the numeric ids, for Tyk Operator, Terraform and GitOps
- `PUT /{type}/by-external-id/{external_id}` creates, updates or does nothing; references by external_id
- Phase 1 types, decisions D1-D4, the omitted-field and authorization rules

### [User Management & RBAC](UserManagement.md)
- Authentication and authorization system
- Role-based access control (RBAC)
- User registration and email verification
- Group-based membership model
- Service accounts (API-key-only automation identities)
- Admin capabilities and permissions
- API key authentication
- Security features and best practices
