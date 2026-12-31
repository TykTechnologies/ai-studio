# Analytics & Monitoring

Tyk AI Studio incorporates an Analytics System designed to collect, aggregate, and provide insights into the usage, cost, and performance of the platform's core components, particularly LLMs, Tools, and Chat interactions.

## Purpose

The Analytics System serves several key purposes:

*   **Cost Tracking:** Monitor spending associated with different LLM providers and models.
*   **Usage Monitoring:** Understand how users and applications are interacting with LLMs and Tools.
*   **Performance Analysis:** Track metrics like latency and token counts for LLM requests.
*   **Auditing & Debugging:** Provide detailed logs of interactions for troubleshooting and security analysis.
*   **Reporting:** Offer data points for dashboards and reports for administrators and potentially end-users.

## Data Collection

The primary point of data collection is the **[Proxy & API Gateway](./proxy.md)**. As requests flow through the proxy:

1.  **Request Details:** Information about the incoming request is captured (e.g., user ID, application ID, requested LLM/route, timestamp).
2.  **LLM Interaction:** Details about the interaction with the backend LLM are recorded (e.g., model used, prompt tokens, completion tokens, latency).
3.  **Cost Calculation:** Using data from the [Model Pricing System](./llm-management.md#model-pricing-system), the cost of the interaction is calculated based on token counts.
4.  **Tool Usage:** If the interaction involved [Tools](./tools.md), relevant details might be logged (e.g., which tool was called, success/failure).
5.  **Chat Context:** For interactions originating from the [Chat Interface](./chat-interface.md), metadata about the chat session might be included.

## Microgateway Analytics Configuration

> **Important:** Analytics must be **explicitly enabled** in the Microgateway configuration for data to appear in AI Studio dashboards. This is a common stumbling block when first deploying edge gateways.

When enabled, the Microgateway batches analytics records and sends them back to AI Studio every few seconds (this interval is configurable). Without this configuration, AI Studio will have no visibility into gateway traffic.

Ensure your Microgateway environment includes the appropriate analytics configuration. The default quickstart and packaged deployments enable this, but custom deployments may not.

The analytics subsystem in the Microgateway also supports plugins, offering multiple ways to handle data:
- Each data class (Analytics, Logs, Budgets) can have its own processor
- Processors can either override or work in parallel with the default batch system

## Architecture

*   **Asynchronous Ingestion:** To minimize impact on request latency, analytics data is typically collected by the Proxy and sent asynchronously to a dedicated analytics database or processing pipeline.
*   **Data Storage:** Analytics records are stored in the application's relational database (PostgreSQL or SQLite, configured via environment variables). The same database used for other application data stores analytics records.
*   **API Endpoints:** Tyk AI Studio exposes internal API endpoints that allow the Admin UI (and potentially other authorized services) to query the aggregated analytics data.

## Key Metrics Tracked (Examples)

*   **Per LLM Request:**
    *   Timestamp
    *   User ID / API Key ID
    *   LLM Configuration ID / Route ID
    *   Model Name
    *   Prompt Tokens
    *   Completion Tokens
    *   Total Tokens
    *   Calculated Cost
    *   Service tier, when the vendor billed the usage at a tier other than list price (for example `batch` for Anthropic Message Batches, `priority` or `flex`)
    *   Latency (ms)
    *   Success/Error Status
*   **Guardrail second opinions:** a guardrail's call to its [judge LLM](./guardrails.md#second-opinion-llm-judge) is recorded with interaction type `guardrail_judge`, against the judge LLM and with no app. It counts toward the judge LLM's budget and analytics, never toward the budget of the app whose request was judged. The [usage report per agent, user or agent type](./agent-identity.md#identity-in-analytics) leaves it out.
*   **Per Tool Call (if applicable):**
    *   Timestamp
    *   Tool ID
    *   Success/Error Status
    *   Latency (ms)
*   **Aggregated Metrics:**
    *   Total cost per user/application/LLM over time.
    *   Total requests per user/application/LLM over time.
    *   Average latency per LLM.
    *   Most frequently used models/tools.

## Monitoring & Dashboards (Admin)

Administrators typically access analytics data via dashboards within the Tyk AI Studio UI.

*   **Overview:** High-level summaries of cost, usage, and requests.
*   **Filtering & Grouping:** Ability to filter data by time range, user, application, LLM configuration, etc.
*   **Visualizations:** Charts and graphs showing trends in cost, token usage, request volume, and latency.
*   **Detailed Logs:** Access to raw or near-raw event logs for specific interactions (useful for debugging).
*   **Spend by service tier:** `GET /api/v1/analytics/service-tier-usage?start_date=YYYY-MM-DD&end_date=YYYY-MM-DD` breaks requests, tokens and cost down by service tier and by model, optionally for one LLM (`llm_id`), App (`app_id`) or tier (`service_tier`; `none` selects list-price traffic). Costs are already at each tier's price, and usage recorded on edge gateways is included. Usage recorded before this version has no tier. On the admin dashboard, the **Service Tiers** panel shows the same breakdown for the selected date range, with untiered traffic shown as "Untiered (list price)" and a tier filter for the per-model table. It appears once some usage ran at a tier other than list price.

### Usage by agent, user and agent type

Records also store who each request was for and which agent made it. `GET /api/v1/analytics/identity-usage` reports spend and tokens per agent, user or agent type. See [Identity in analytics](./agent-identity.md#identity-in-analytics).

The cost of coding agents, per agent type and per session, is under **Coding agents → Coding sessions**. See [Coding Agents](./coding-agents.md#coding-sessions). That page also shows the [cost by repository](./coding-agent-repository-cost.md), if the clients name it.

### LLM performance

The provider and model pages have a **Performance** section. It shows time to first token, output speed, end-to-end latency, error rates and where the time goes (gateway or provider), at a percentile you choose. See [LLM Performance](./llm-performance.md).

### Days are UTC days

The daily charts and reports for usage and cost, and the daily charts of the Compliance overview, use UTC days, whatever time zone the server or the database is set to. Before 2.4, they used the time zone of the database session on PostgreSQL.

### How long records are kept

By default, all records are kept. An administrator can have old ones deleted; usage and cost reports then still show the same totals. See [Data Retention](./data-retention.md).

## Integration with Other Systems

*   **[Budget Control](./llm-management.md#budget-control-system):** Analytics data (specifically cost) is likely used by the Budget Control system to track spending against defined limits.
*   **[Model Pricing](./llm-management.md#model-pricing-system):** The pricing definitions are crucial for calculating the cost metric within the analytics system.
*   **[Spend Anomaly Detection](./spend-anomalies.md):** Compares each App's, LLM's, Team's and the organization's spend with its own recent history and raises an anomaly when it runs well above it.

By providing detailed analytics, Tyk AI Studio enables organizations to effectively manage costs, understand usage patterns, and ensure the optimal performance of their AI interactions.
