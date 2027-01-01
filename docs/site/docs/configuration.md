---
title: "Initial Configuration"
weight: 2
# bookFlatSection: false
# bookToc: true
# bookHidden: false
# bookCollapseSection: false
# bookComments: false
# bookSearchExclude: false
---

# Initial Configuration

This guide covers the essential first steps to take within the Tyk AI Studio UI after successfully deploying the platform using one of the installation methods:

- [Docker Compose](./deployment-docker.md)
- [Kubernetes / Helm](./deployment-helm-k8s.md)
- [Bare Metal / VM (DEB/RPM Packages)](./deployment-packages.md)

## 1. First Login

1.  **Access the UI:** Open your web browser and navigate to the `SITE_URL` specified during deployment (e.g., `http://localhost:8080`).
2.  **Register an account:** If `ALLOW_REGISTRATIONS=true` (the default for new deployments), click **Register** to create your admin account. The first registered user automatically becomes the administrator.

## 2. Add Your LLM API Keys

Tyk AI Studio pre-populates OpenAI and Anthropic LLM configurations on first startup. These are already wired to placeholder secrets (`OPENAI_KEY` and `ANTHROPIC_KEY`) — you just need to fill in your actual API keys.

1.  **Navigate to Secrets:** In the admin UI sidebar, go to **Settings → Secrets**.
2.  **Edit `OPENAI_KEY`:** Click on the `OPENAI_KEY` secret, then click **Edit** and paste your OpenAI API key.
3.  **Edit `ANTHROPIC_KEY`:** Do the same for `ANTHROPIC_KEY` with your Anthropic API key.

The pre-created LLM configs reference these secrets using the format `$SECRET/OPENAI_KEY`. For more on secrets management, see the [Secrets](./secrets.md) documentation.

### Adding More LLM Providers

To connect additional providers (Gemini Platform (Vertex), Ollama, Azure, etc.):

1.  Navigate to **LLM Management** in the sidebar and click **Add LLM Configuration**.
2.  Select the provider and enter the configuration details (name, model identifiers, base URL if applicable).
3.  For the API key, create a new secret in **Settings → Secrets** and reference it as `$SECRET/YOUR_SECRET_NAME` in the API Key field.

For more details, see the [LLM Management](./llm-management.md) documentation.

## 3. Push Configuration to Edge Gateways

If you are running a Microgateway (hub-spoke deployment), you need to push the updated configuration after adding your API keys:

1.  Navigate to **Portal administration → Edge Gateways** in the sidebar.
2.  Verify your edge gateway shows as **Connected**.
3.  Click **Push Configuration** to sync the latest settings.

Once the sync status shows **Synced**, the Microgateway is ready to proxy LLM requests. This LLM is now available for use within Tyk AI Studio, subject to [User/Group permissions](./user-management.md).

## 4. Verify Core System Settings

While most core settings are configured during deployment, you can usually review them within the administration UI:

*   **Site URL:** Check that the base URL for accessing the portal is correct.
*   **Email Configuration:** If using features like user invites or notifications, ensure SMTP settings are correctly configured and test email delivery if possible ([Notifications](./notifications.md)).

## 5. Configuration Reference (Deployment)

Remember that fundamental system parameters are typically set via environment variables or Helm values *during deployment*. This includes:

### Core System Settings
*   Database Connection (`DATABASE_TYPE`, `DATABASE_URL`, and for Postgres optionally `DATABASE_SCHEMA`)
*   License Key (`TYK_AI_LICENSE`)
*   Secrets Encryption Key (`TYK_AI_SECRET_KEY`). Required: from 2.4.0 AI Studio does not start without it, or with one of the exact example values `your-secret-key-here`, `your-secret-key`, `your-generated-secret-key`, `production-secret-key`, `CHANGE-ME-generate-with-openssl-rand-hex-16`, `CHANGE-ME-first-secret` and `dev-secret-key-change-in-production`, or any value containing `__REPLACE_WITH_`. Generate one with `openssl rand -hex 32` and keep it: a different key cannot read what the old one stored. See [Secrets](./secrets.md).
*   Environment variables `$ENV/` references may read (`AI_STUDIO_ENV_REF_ALLOWLIST`, comma-separated; empty by default, so no `$ENV/` reference resolves). See [Secrets](./secrets.md).
*   Base URL (`SITE_URL`)
*   Email Server Settings (`SMTP_*`, `FROM_EMAIL`)
*   Registration Settings (`ALLOW_REGISTRATIONS`, `FILTER_SIGNUP_DOMAINS`)
*   Read-only console for externally managed objects (`EXTERNALLY_MANAGED_READ_ONLY`, default `false`). When `true`, the admin console offers no edit or delete for objects that carry a `managed_by` (applied by `external_id`, for example by an operator); when `false` it shows a warning in their edit forms instead. The API is unchanged either way.
*   Log Level (`LOG_LEVEL`: `trace`, `debug`, `info`, `warn`, `error`; default `info`)
*   SQL values in logs (`DB_LOG_SQL_PARAMS`, default off). AI Studio logs SQL statements at `debug`, and slow or failed ones at any level, with their placeholders only, never the values: those are rows' contents, credentials included. `DB_LOG_SQL_PARAMS=true` logs the values too (AI Studio logs a warning at startup when it is set). Use it only for local debugging. The Microgateway reads the same variable.

### Sharing a Postgres database
Studio's table names are unprefixed and include common ones such as `users`, `roles` and `audit_records`. To run Studio in a database another application also uses, set `DATABASE_SCHEMA` to a lower-case schema name: Studio creates the schema if it does not exist (the database user needs the `CREATE` privilege on the database for that, or create the schema beforehand) and keeps all of its tables there, whatever `search_path` the database defaults to. A `DATABASE_URL` that sets a different `search_path` is refused.

Several Studio replicas can share one database (and schema). On start, each migrates and seeds the database under a Postgres advisory lock, so replicas starting together take turns; one that is waiting logs `Another Studio instance is migrating this database`. The lock belongs to a transaction, so the server releases it if the holder dies. A replica gives up waiting after `MIGRATION_LOCK_TIMEOUT` (default `15m`) and exits with an error naming the lock; raise it if your migrations take longer.

`CLUSTER_NODE_LABEL` names a replica, for example after its site (`site-a`, `site-b`). The label is shown for each replica on the cluster status (`GET /api/v1/cluster/status`) and in the **Held by** column and the detail page of the Edge Gateways list, so you can see which site holds each edge's connection. It takes at most 64 characters: letters, digits, spaces and `. _ - : / ( )`; any other value stops start-up with an error naming the setting. Unset, every replica is labelled `studio`.

### SQLite connection string
With `DATABASE_TYPE=sqlite`, `DATABASE_URL` is a file path (default `midsommar.db`), optionally with go-sqlite3 parameters after `?`. For a file database Studio adds `_journal_mode=WAL`, `_busy_timeout=5000`, `_synchronous=NORMAL` and `_txlock=immediate` unless the URL already sets them (in either spelling the driver accepts, such as `_journal` or `_timeout`). It also drops `cache=shared`, which causes table-level lock errors under concurrent writes. The Microgateway uses the same rules. Without them, a create that checks for duplicates before writing could fail with `database is locked` while a background task wrote at the same moment. WAL mode keeps `-wal` and `-shm` files next to the database, so the directory must be writable. To back up a running database, use `sqlite3 midsommar.db ".backup backup.db"` (or `VACUUM INTO`), or stop Studio and copy all three files. To restore a backup, stop Studio, delete the `-wal` and `-shm` files, then copy the backup in: a leftover `-wal` file from a Studio that didn't shut down cleanly is replayed onto the restored file and corrupts it (`database disk image is malformed`). WAL does not work on network filesystems such as NFS or SMB: for a database on one, set `_journal_mode=DELETE` in `DATABASE_URL`. In-memory URLs are used unchanged.

### Postgres connection string
`DATABASE_URL` takes a `postgres://` URL or `key=value` pairs, with any option the pgx driver accepts. Without `sslmode`, Studio uses TLS when the server offers it and a plain connection when it does not (`prefer`); set `sslmode=require` or `verify-full` to insist on TLS. Every connection Studio makes, including the one it keeps open for LISTEN/NOTIFY, uses the same string.

### Postgres with a standby (failover)
For AI Studio in two sites over one replicated database, see [Active-Active (Two Sites)](./deployment-active-active.md): what the database needs (synchronous replication, a witness for automatic failover) and the runbooks. The settings themselves are below.

`DATABASE_URL` may name several hosts. With `target_session_attrs=read-write`, Studio connects to the one that takes writes, whichever it is at the time:

```
DATABASE_URL=postgres://studio:secret@pg-a:5432,pg-b:5432/studio?target_session_attrs=read-write
```

Studio then follows a failover without a restart:

*   **The primary is lost and the standby promoted.** Broken connections are dialled again and reach the promoted node. Statements in flight at that moment fail.
*   **The primary is demoted but keeps running** (a switchover, or a failover manager fencing it). Its connections stay open and would fail every write with `read-only transaction` (SQLSTATE 25006). Studio notices from the first refused write, or within 5 seconds from a periodic check when it is idle, closes the pool's connections and dials them again. The connection it keeps for LISTEN/NOTIFY does the same.
*   The log says `The database failed over: the writable server is now …`.

A single name in front of the database (a virtual IP or a DNS record your failover manager moves) works too: the same check moves Studio's connections once the name points at the new primary. Without `target_session_attrs=read-write` a multi-host URL connects to the first host that answers, which may be the standby; always set it.

The pool is tuned with these variables (Postgres only; SQLite ignores them):

| Variable | Default | Purpose |
|---|---|---|
| `DATABASE_MAX_OPEN_CONNS` | no limit | Most connections a replica opens. Set it so that all replicas together stay under the server's `max_connections`. |
| `DATABASE_MAX_IDLE_CONNS` | `2` | Idle connections kept open. |
| `DATABASE_CONN_MAX_LIFETIME` | `30m` | Connections older than this are closed and replaced, so after a planned switchover they also move to the new primary on their own. `0` never closes them. |
| `DATABASE_CONNECT_TIMEOUT` | `10s` | Time allowed for one connection attempt, unless `DATABASE_URL` sets `connect_timeout` itself. With several hosts it is how long an unreachable one delays reaching the next. |
| `DATABASE_STARTUP_TIMEOUT` | `60s` | How long AI Studio waits at start-up for a database that answers and takes writes before it exits. `0` makes one attempt. |
| `DATABASE_READY_GRACE` | `30s` | How long the database may be unreachable before `/ready` fails (see below). `0` fails it as soon as the database does not answer a ping, as before 2.3. |
| `DATABASE_WRITE_RETRY_WINDOW` | `15s` | How long a request waits for a writable server during a failover before it is answered `503 database_unavailable`. `0` turns the wait off. |

**What an unreachable first host costs.** Hosts are tried in the order `DATABASE_URL` lists them. A host that refuses the connection (its Postgres is stopped) costs nothing. A host that does not answer at all (its machine or site is down, or a firewall drops the packets) costs the full connect timeout for every *new* connection, twice when `sslmode` allows both a TLS and a plain attempt (the default, `prefer`), before the next host is tried: 20 seconds with the defaults. Connections that are already open are not affected, but requests that need a new one wait that long. For a multi-host URL set a lower timeout, for example `DATABASE_CONNECT_TIMEOUT=3s` (or `connect_timeout=3` in the URL), and set `sslmode` to `require` or `disable` rather than leaving it at `prefer`; once the failed site is not coming back soon, put the surviving host first.

**Starting while the database is away.** A Studio that starts while its database is down, not up yet, or failing over waits for it, up to `DATABASE_STARTUP_TIMEOUT`, rather than exiting: it retries, at first after half a second and then every 5 seconds, and logs each kind of failure once (`Waiting for the database (up to DATABASE_STARTUP_TIMEOUT, 1m0s): …`) and its progress every 10 seconds. It waits while only a read-only server answers too (a hot standby, or a demoted primary, reached without `target_session_attrs=read-write`), because it migrates the schema at start and never does that on a standby. When the time is up it exits with `no writable database within DATABASE_STARTUP_TIMEOUT`. Neither `/health` nor `/ready` answers during the wait: on Kubernetes give AI Studio a `startupProbe` whose budget (`failureThreshold` × `periodSeconds`) is at least `DATABASE_STARTUP_TIMEOUT` plus the time migrations take, so the pod is not restarted while it waits. SQLite is opened once, as before.

**Requests during a failover.** A database statement that fails before it reaches a writable server (the primary is down, or has just been demoted and refuses writes) is tried again until a writable server answers, for up to `DATABASE_WRITE_RETRY_WINDOW`; a request made during an automatic failover therefore takes a few seconds longer instead of failing, and what it writes is written once. Beginning a transaction waits the same way. A statement inside a transaction that was already open when the primary was lost is not tried again, and neither is one that may have reached the server; those requests, and any made when no primary takes over within the window, are answered `503` with `Retry-After` and `errors[0].code` `database_unavailable` (sign-in and session checks too, rather than `401`), and nothing they began is kept. Connections to a database host that has gone are dropped within about 10 seconds (TCP keep-alives and, on Linux, `TCP_USER_TIMEOUT`), so a request does not hang on one. At most 512 statements wait at once, and once one has waited the whole window without a primary, statements failing in the next window are answered at once, so in a longer outage a request is answered within about one window. The wait applies to the management API, sign-in and the embedded gateway. Edges' calls to AI Studio and its background work do not wait: they fail at once as before, so an edge moves to its other control plane straight away. `aistudio_db_write_retries_total` and `aistudio_db_write_hold_seconds` count and time the waits, `aistudio_db_writes_held` shows how many wait now, and `aistudio_db_unavailable_responses_total` counts the `500`s answered as `503`. The link between a `500` and the outage is by time: while the database is unavailable, a `500` of another cause is also answered `503`.

*Sizing the window.* Make `DATABASE_WRITE_RETRY_WINDOW` longer than the time your failover manager leaves the database without a primary: its detection delay plus the promotion, plus the time for the new primary to accept writes. For example a manager that declares the primary dead after 10 seconds and promotes in about 5 needs at least 15 seconds, so 20 is safer; with a longer window requests wait longer before a `503`. The readiness grace (`DATABASE_READY_GRACE`) must stay longer than the window, so a replica is not taken out of rotation while its requests are still being held. AI Studio logs a warning at start when it is not.

At start Studio logs the pool's settings at `debug` (`Database pool: 2 host(s), target_session_attrs=read-write, …`).

**Readiness during a failover.** Studio checks its database every 5 seconds and `/ready` (and `/readyz`) answers from what that check last saw, with the state in the body: `"database": "writable"`, `"read_only"` or `"unreachable"`, and `"database_since"`, when it last changed.

| Database | `/ready` | `/ready?require=write` |
|---|---|---|
| writable | 200 | 200 |
| read-only (a standby, or a primary being demoted) | 200 | 200 for `DATABASE_READY_GRACE`, then 503 |
| unreachable | 200 for `DATABASE_READY_GRACE`, then 503 | 200 for `DATABASE_READY_GRACE`, then 503 |

The grace runs from when the database stopped taking writes, and it is not restarted when the database moves between read-only and unreachable. A failover shorter than the grace therefore keeps every replica in the load balancer, so requests that need the database get an answer from Studio rather than a refused connection; a replica that alone cannot reach the database for longer leaves the load balancer until it can. Use `/ready?require=write` as the health check of a load balancer that should send traffic only to replicas that can save. `/health` (and `/healthz`), the liveness probe, never looks at the database, so a replica is not restarted for a database outage.

*   **When it notices.** The check runs every 5 seconds and one check may take as long as a connection attempt to every host in `DATABASE_URL` plus 3 seconds: `(1 + fallbacks) × DATABASE_CONNECT_TIMEOUT + 3s`, where `sslmode=prefer` (the default) makes two attempts per host. So the grace starts at most 5 seconds plus that bound after the database was lost: 28 seconds for one host with the defaults, 14 seconds with `DATABASE_CONNECT_TIMEOUT=3s` and `sslmode=disable` on two hosts (two attempts of 3 seconds, plus 3, plus the 5-second period). That bound is reached only when hosts do not answer at all; a stopped PostgreSQL refuses the connection and is noticed at the next check. Read-only is noticed at once when a write is refused. `/ready` can therefore stay 200 for up to the grace plus that delay.
*   **How to choose the grace.** Three times decide it. Your failover manager's time to promote the standby (its detection time plus the promotion) is how long there is no primary: tests measured 14.6 seconds with a failover manager detecting the loss in 10 seconds. The write-hold window (`DATABASE_WRITE_RETRY_WINDOW`, 15 seconds) is how long Studio holds a request that needs the database before answering `503` with `Retry-After`. The grace must be longer than both, so that a replica is still in the load balancer when a held request is answered and when the new primary is up; the default of 30 seconds is. A longer grace keeps a replica that is cut off from the database on its own (a network partition between sites) in the load balancer for longer, answering `503` to requests that need the database. With the default grace such a replica leaves the load balancer between 30 and 30 + 5 + the probe bound seconds after the cut (tests measured 35 seconds for one host behind a connection that was cut).
*   **With `DATABASE_READY_GRACE=0`** `/ready` pings the database in the request and fails as soon as the ping does, exactly as before 2.3; the body still carries the database's state, and `require=write` still needs a writable database.
*   **At start-up** Studio does not answer `/ready` with 200 before it has reached its database and checked its migrations.
*   **With SQLite** `/ready` is the ping alone, as before 2.3, and `require=write` is the same as without it.

`GET /api/v1/cluster/status` warns while the replica answering it sees its database as read-only, naming that replica by its `CLUSTER_NODE_LABEL` and node ID (in a partition one site may see the database and the other not), and the metrics `aistudio_db_writable` and `aistudio_db_failovers_total` follow the same check (see [Observability](./observability.md#database-metrics)).

### Behind PgBouncer
Studio works behind PgBouncer in transaction mode with these settings:

*   **Use the simple protocol.** Add `default_query_exec_mode=simple_protocol` to `DATABASE_URL`, for example `postgres://studio:secret@pgbouncer:6432/studio?default_query_exec_mode=simple_protocol`. Without it, Studio prepares statements on the server, which fails with `prepared statement ... already exists` when PgBouncer's `max_prepared_statements` is `0`. With prepared statement support enabled in PgBouncer, an upgrade that changed tables has also been seen to fail with `cached plan must not change result type`. Upgrades from 2.2.0 and restarts behind PgBouncer work with the simple protocol.
*   **Notifications do not pass through.** LISTEN needs a session, so behind transaction pooling the cluster event log and edge push delivery fall back to polling, at most a second late. The Postgres chat queue (`QUEUE_TYPE=postgres`) needs LISTEN, so use the in-memory or NATS queue instead.
*   **`DATABASE_SCHEMA` needs a pinned `search_path`.** PgBouncer does not keep a client's `search_path` on PostgreSQL before 18, because the server does not report it. Give Studio its own database role and pin the schema on that role (`ALTER ROLE studio SET search_path = studio`), or use session pooling.

Session pooling needs none of these settings.

### CSRF protection
Cookie-authenticated writes (anything the admin UI or portal does while signed in) carry a CSRF token, and when the site is served over HTTPS the request must also carry an `Origin` or `Referer` header naming the site; a request with neither is refused with `403 - referer not supplied`. On plain HTTP neither header is required. Calls authenticated with an API token in the `Authorization` header are exempt from CSRF checks entirely. The SAML assertion consumer service (`POST /auth/{profileId}/saml/callback`) is exempt too, because the identity provider posts to it from its own page; see [SSO Authentication Endpoints](sso.md#sso-authentication-endpoints). Behind a TLS-terminating proxy, forward `X-Forwarded-Proto: https` so the HTTPS rules apply. In `DEVMODE` the `SITE_URL` host is trusted as an origin automatically; add further `host[:port]` values with `CSRF_TRUSTED_ORIGINS` (comma-separated).

CSRF tokens are signed with a key generated when Studio starts, so a restart invalidates tokens held by open browser tabs, and replicas behind a load balancer do not accept each other's tokens. Set `CSRF_KEY` to a long random secret, the same on every replica, to keep tokens valid across restarts and replicas. `CSRF_COOKIE_NAME` renames the CSRF cookie (default `_gorilla_csrf`) if another application on the same domain uses that name.

### MCP OAuth client registration
MCP clients register themselves through dynamic client registration (`/oauth/register_client`). Registration is open, and only redirect URIs on `https`, `http` on a loopback host, or a private-use scheme are accepted (see [MCP OAuth](./mcp-oauth.md#redirect-uris)).

| Variable | Default | Description |
|---|---|---|
| `OAUTH_REGISTRATION_POLICY` | `open` | `open` accepts any redirect URI that passes the rules above. `allowlist` also requires its host or scheme to be listed in `OAUTH_REGISTRATION_REDIRECT_HOSTS`. Any other value stops AI Studio from starting. |
| `OAUTH_REGISTRATION_REDIRECT_HOSTS` | | Comma-separated host names (matched against `http` and `https` redirect URIs on any port) and schemes with a trailing colon (`cursor:`, `vscode:`). Required with `allowlist`. |
| `OAUTH_EXTRA_REDIRECT_SCHEMES` | | Comma-separated private-use redirect schemes to accept in addition to reverse-domain schemes and the built-in `cursor`, `vscode` and `vscode-insiders` (see [MCP OAuth](./mcp-oauth.md#redirect-uris)). An entry that is not a URI scheme, or is `http`, `https`, a `web+` scheme or an always-refused scheme such as `javascript`, stops AI Studio from starting. |

### MCP OAuth tokens
The MCP OAuth token endpoint issues short-lived access tokens and single-use refresh tokens (see [MCP OAuth](./mcp-oauth.md#tokens)).

| Variable | Default | Description |
|---|---|---|
| `OAUTH_ACCESS_TOKEN_TTL` | `1h` | How long an access token is valid, as a Go duration (`15m`, `1h`). |
| `OAUTH_REFRESH_TOKEN_TTL` | `720h` | How long a refresh token is valid. Each refresh issues a new refresh token with this lifetime, so an MCP client that keeps refreshing stays signed in. Coding tools are also held to `OAUTH_SIGN_IN_MAX_LIFETIME`. |
| `OAUTH_SIGN_IN_MAX_LIFETIME` | `720h` | How long a [coding tool](./coding-agent-sign-in.md) can stay signed in, counted from the sign-in, however often it refreshes. The user then signs in again. An access token issued just before the end stays valid for its own lifetime. Other MCP clients are not affected. |

A value that is not a positive duration stops AI Studio from starting.

### Trusted proxies

AI Studio limits sign-in attempts per address and records the address in the [audit trail](./audit-trail.md). Microgateway plugins get it as `RemoteAddr`. Behind a proxy or load balancer, the client's address is in the `X-Forwarded-For` header. `TRUSTED_PROXIES` says which proxies are believed about it, on AI Studio and on each Microgateway.

| `TRUSTED_PROXIES` | Who is believed |
|---|---|
| not set | A sender with a private address, about the last address in the header. This fits one ingress controller or load balancer in the same network that adds the client's address. |
| IP addresses and CIDR ranges, with commas between them | Only these. List every proxy that adds the client's address to the header. A range can be at most `/8` for IPv4 and `/16` for IPv6. |
| `none` | No proxy. The address is that of the connection. |

Set it in these cases:

- **The load balancer has public addresses:** list them. Without that, everyone behind it counts as one address.
- **Two proxies stand in a row:** list both. Without that, everyone behind the first one counts as one address.
- **The load balancer or a Kubernetes Service only passes connections on**, or replaces the client's address with a node's, and does not write the header: set `none`. If its address is private, do this even if you never set `TRUSTED_PROXIES`. AI Studio can't detect this case, so nothing warns you. Everyone behind it then counts as one address.
- **Clients on a private network connect directly**, without a proxy: set `none`. If others come through a proxy, list the proxy instead.

To check the setting, open **Settings > Rate limiting**: it shows your own address as AI Studio sees it. In the first two cases, a warning in the log names the setting, at most once an hour. A value that can't be read or a range that is too wide, such as `fd00::/8`, stops AI Studio and the Microgateway from starting. Both Helm charts have it as `config.trustedProxies`.

### Serving under a path prefix

To serve AI Studio under a path such as `https://example.com/ai-studio` instead of at the root of its own host name, set `BASE_PATH=/ai-studio` and include the prefix in `SITE_URL` (`SITE_URL=https://example.com/ai-studio`). The admin interface, portal, chat and API are then served under the prefix, and session and CSRF cookies are scoped to it. A reverse proxy in front of Studio may forward requests with or without the prefix; both work. OAuth clients that discover the authorization server from its issuer URL look for the metadata at `/.well-known/oauth-authorization-server/ai-studio` on the host root. Studio answers that path itself, so a reverse proxy that forwards it unchanged needs nothing more; one that only forwards the prefix must also forward `/.well-known/oauth-authorization-server/ai-studio` and every path below it, unchanged. The paths below it are for [coding tools](./coding-agent-sign-in.md): OpenCode asks for `/.well-known/oauth-authorization-server/ai-studio/x/opencode`. The OAuth consent redirect and the endpoints in that metadata are built from the origin of `SITE_URL` (`AUTH_SERVER_URL`) plus `BASE_PATH`, so a path in `SITE_URL` without `BASE_PATH` does not move them.

### Endpoint URLs shown in the portal

AI Studio builds the tool and datasource URLs that the portal and admin pages show from two settings:

*   `TOOL_DISPLAY_URL`: the base of every tool endpoint shown. A tool is shown at `{TOOL_DISPLAY_URL}/tools/{slug}` (REST) and `{TOOL_DISPLAY_URL}/tools/{slug}/mcp` (MCP).
*   `DATASOURCE_DISPLAY_URL`: the base of the datasource endpoints shown.

Each one falls back to `PROXY_URL` when it is not set. Studio only displays these URLs; it never calls them. So set each one to the address your developers' clients will actually reach:

*   **The edge gateway (Microgateway)**, in a hub-and-spoke deployment where developers call the edge:

    ```bash
    TOOL_DISPLAY_URL=http://edge-gateway.internal:9091
    DATASOURCE_DISPLAY_URL=http://edge-gateway.internal:9091
    ```

*   **The embedded gateway**, when developers call AI Studio's own gateway (port `9090` by default):

    ```bash
    TOOL_DISPLAY_URL=http://ai-studio.internal:9090
    DATASOURCE_DISPLAY_URL=http://ai-studio.internal:9090
    ```

*   **Your own DNS name or load balancer** in front of one or more gateways, the usual choice in production:

    ```bash
    TOOL_DISPLAY_URL=https://ai-gateway.example.com
    DATASOURCE_DISPLAY_URL=https://ai-gateway.example.com
    ```

Both the embedded gateway and edge gateways serve the same tool REST and MCP endpoints. Choose the address by where your clients should connect, not by which gateway runs the tool. Clients send their App credentials to this address, so use `https` anywhere outside a trusted network.

### Unified Endpoint (Main Ingress)
The gateway's OpenAI-compatible ingress (`{base}/chat/completions`, `{base}/completions`, `{base}/models`) sits at `/v1` by default. Move it when embedding the gateway in a host that already owns `/v1`, or remove it entirely; the per-LLM endpoints (`/ai/`, `/llm/`, `/anthropic/`) are unaffected either way.

*   Base path (`UNIFIED_ROUTER_PATH`): default `/v1`
*   Disable entirely (`UNIFIED_ROUTER_DISABLED`): default `false`

The Microgateway reads the **same settings under different names** — `GATEWAY_UNIFIED_ROUTER_PATH` and `GATEWAY_UNIFIED_ROUTER_DISABLED`. Set both sides to the same value in a hub-and-spoke deployment: the Developer Portal advertises the Main Ingress on an App's detail page using the **hub's** value, so a hub and edge that disagree send developers to a URL the edge does not serve. See [Proxy & API Gateway](./proxy.md#configuring-the-main-ingress).

### Gateway request limits
The embedded gateway and the Microgateway read the same variable names. See [Request limits and client headers](./proxy.md#request-limits-and-client-headers).

*   Largest request body in bytes (`PROXY_MAX_REQUEST_BODY_BYTES`): default `67108864` (64 MiB). Unset or `0` keeps the default. A value that is not a whole number keeps the default in AI Studio, but stops the Microgateway from starting. A larger body is refused with `413`. `/v1/chat/completions`, `/v1/completions`, `/v1/decisions` (or your own base path) and `/ai/{route}/v1/decisions` also refuse a body over 10 MiB, whatever this setting is. Native API operations keep their own limits (below).
*   Extra client headers never forwarded to a vendor (`PROXY_STRIP_CLIENT_HEADERS`): comma-separated header names, added to the built-in list; a trailing `*` names a prefix (`X-Internal-*`). Default: none.

The Microgateway also has a setting for how much of one answer it keeps in memory, `GATEWAY_MAX_RESPONSE_SIZE`. The embedded gateway's limit is fixed at the same default, 50 MiB. See [Large answers](./proxy.md#large-answers).

### Gateway for agent plugins
`AGENT_GATEWAY_URL` is the base URL of the gateway that [agent plugins](./plugins-studio-agent.md) send their LLM and decision calls to. Default: AI Studio's embedded gateway, `http://localhost:<PROXY_PORT>`. Set it to send these calls through a Microgateway, for example `https://gateway.example.com:8080`.

*   Use `http://` or `https://` and a host, optionally with a port and a base path. AI Studio does not start with a user name, password, query or fragment in it.
*   **`http://` sends the App's credential and the prompts unencrypted.** Use `https://` outside a trusted network.
*   The agent's App and its LLM must be available in the Microgateway's namespace. If the Microgateway does not serve the App's namespace, calls fail with a `401` that names `AGENT_GATEWAY_URL`.

### Native API operations (Message Batches)
SDK features served as native API operations on `/llm/call/{llmSlug}/...`, such as Anthropic Message Batches, have a few limits of their own. Unset or `0` keeps the default, and the Microgateway reads the same variable names.

*   Body limit of a batch create in bytes (`NATIVE_API_MAX_BODY_BYTES`): default `67108864` (64 MiB), at most 256 MiB
*   Batch creates admitted at once (`NATIVE_API_MAX_CONCURRENT_CREATES`): default `4`; further creates wait
*   Requests per batch when the LLM has filters (`NATIVE_API_MAX_FILTERED_ITEMS`): default `10000`
*   Remote guardrail provider calls one batch create or upload may make (`NATIVE_API_MAX_GUARDRAIL_CALLS`): default `10000`; a batch that needs more is refused with HTTP 400. Guardrails in [log-only mode](./filters.md#log-only-mode) have a second budget of the same size, so one batch can make up to twice as many billed calls
*   In-progress batches per App and LLM (`NATIVE_API_MAX_IN_PROGRESS_PER_APP`): default `0`, no cap

Batches nobody downloads are accounted by a background reconciler on the gateway that created them. Its timings take Go durations (`45s`, `5m`):

*   How often it looks for due batches (`NATIVE_API_RECONCILE_INTERVAL`): default `30s`
*   Batches one pass takes (`NATIVE_API_RECONCILE_BATCH`): default `50`
*   Batches handled at once (`NATIVE_API_RECONCILE_WORKERS`): default `4`
*   Wait before polling an unfinished batch again (`NATIVE_API_POLL_INTERVAL`): default `2m`
*   Longest wait after repeated failed polls (`NATIVE_API_POLL_MAX_BACKOFF`): default `30m`; the wait doubles after each failure, and is never shorter than the poll interval

A batch's `results_url` uses `PROXY_URL` (Microgateway: `GATEWAY_PUBLIC_URL`) as its base when set, and is a relative path otherwise. See [Proxy & API Gateway](./proxy.md#message-batches-and-other-native-api-operations).

### Gemini Platform (Vertex) host credentials
A Gemini Platform (Vertex) LLM normally carries its own Google credential in its API key, as a service account key or a Workload Identity Federation config. If an operator wants key-less Vertex LLMs to use the host's Google identity instead, they can opt in:

*   Use the host's Application Default Credentials for Vertex LLMs with an empty API key (`AI_STUDIO_VERTEX_ADC`): default `false`. When it is on, the lookup order is `GOOGLE_APPLICATION_CREDENTIALS`, then gcloud user credentials, then the GCP metadata server (GKE Workload Identity, Cloud Run, Compute Engine).

The same setting governs **every Workload Identity Federation credential** (an `external_account` config, or an `impersonated_service_account` whose source is one). WIF acts with an identity the host supplies, such as a Kubernetes projected token, the instance metadata service, the AWS environment or certificate files. Without the setting, every WIF credential is refused, whatever its `credential_source`. It is refused both when the LLM is saved and when a request uses it, and the error names the setting. To use WIF, set `AI_STUDIO_VERTEX_ADC=true` on AI Studio **and on every edge gateway** that serves the LLM. A service account key needs no setting.

The setting is off by default because it is a deliberate exception to the rule that the gateway never reads vendor credentials from the host. An LLM's own credential always takes precedence. When the setting is off, a key-less Vertex LLM is refused on gateway routes with an error that names this setting. The Microgateway reads the same variable, and each edge then needs its own GCP identity with access to Vertex AI. The startup log of AI Studio and of each edge says, in one line at info level, whether the setting is on and whether host credentials were found; when the setting is on but no credentials were found, the line is a warning. It never logs the credentials themselves.

### Trusted prompt templates
*   Shortest constant at an anchored edge of a [trusted prompt template](./guardrails.md#trusted-prompt-templates) (`PROMPT_TEMPLATE_MIN_ANCHORED_CONST_BYTES`): default `16`, from `8` to `32`. This is the first part of a template anchored at the start, or the last of one anchored at the end; every other constant needs 32 bytes. Raise it to `32` for one rule everywhere. Edge gateways accept whatever their AI Studio approved, so the setting is only needed on AI Studio.

### Projects (Enterprise)
Projects add no environment variables. Their two settings, **Personal keys** and **Require a project** (both off by default), are stored in the database and set on **Settings > Projects** or with `PUT /api/v1/project-settings`; they apply to the embedded gateway and to every edge gateway that supports projects (edges released before project support do not apply **Require a project**). On edge gateways, personal project keys need full credential sync (`EDGE_CREDENTIAL_SYNC=full`, Enterprise): an edge that validates keys on demand, the default, refuses them with `403 personal_keys_unavailable`. See [Projects for Administrators](./projects-admin.md#settings-projects).

### Audit Trail (Enterprise)
Every action on the management API is recorded for incident reconstruction. On by default in Enterprise Edition.

*   Enable (`AUDIT_ENABLED`): default `true`
*   Storage (`AUDIT_STORE_TYPE`): `db` (default), `file`, or `both`; file path and format via `AUDIT_FILE_PATH`, `AUDIT_FILE_FORMAT`
*   Retention (`AUDIT_RETENTION_DAYS`): default `90`, `0` keeps forever
*   Depth (`AUDIT_DETAILED_RECORDING`, `AUDIT_RECORD_READS`): default `false`
*   Redaction additions (`AUDIT_REDACT_KEYS`, `AUDIT_REDACT_HEADERS`): comma-separated, extend the built-in secret detection

See [Audit Trail](./audit-trail.md) for the record schema, redaction rules and API.

### Agent Call Tracing (Enterprise)
Turns gateway traffic into sessions, turns and span trees. Off by default. It runs only in Enterprise Edition with a valid license and `AGENT_TRACING_ENABLED=true`; in Community Edition the setting is ignored with a warning. Invalid values log a warning at start-up and fall back to the default.

*   Enable (`AGENT_TRACING_ENABLED`): default `false`
*   Key (`AGENT_TRACING_KEY`): root key for fingerprints and payload encryption; falls back to `TYK_AI_SECRET_KEY`
*   Capture queue (`AGENT_TRACING_QUEUE_MAX_EVENTS`, `AGENT_TRACING_QUEUE_MAX_BYTES`, `AGENT_TRACING_MAX_STREAM_BUFFER_BYTES`): defaults `10000`, `67108864`, `1048576`
*   Content (`AGENT_TRACING_CONTENT_DEFAULT_MODE`, `AGENT_TRACING_CONTENT_MAX_REQUEST_OVERRIDE`, `AGENT_TRACING_STORE_CONTENT_MODE_CAP`): `off`, `metadata`, `hashed`, `redacted` or `full`; defaults `off`, `metadata`, `full`
*   `AGENT_TRACING_CONTENT_CEILING`: the highest content mode any App, the default or a request header may reach. Unset, it is the higher of the default and the request override (`metadata` with the defaults), so an App set to `redacted` or `full` captures only `metadata`. The shipped `.env.example` files set it to `redacted`.
*   Correlation timeouts (`AGENT_TRACING_TURN_IDLE_TIMEOUT`, `AGENT_TRACING_SESSION_IDLE_TIMEOUT`): defaults `5m`, `30m`
*   Inferred session caps (`AGENT_TRACING_SESSION_MAX_DURATION`, `AGENT_TRACING_SESSION_MAX_SPANS`): defaults `4h`, `5000`; a longer or larger inferred session continues in a new one at its next turn
*   Retention (`AGENT_TRACING_METADATA_RETENTION_DAYS`, `AGENT_TRACING_PAYLOAD_RETENTION_DAYS`): defaults `30`, `7`; payloads never outlive metadata
*   OTel exporters (`AGENT_TRACING_EXPORTERS_FILE`): path to a YAML file with an `exporters:` list

Microgateway edges also read `AGENT_TRACING_ENABLED`, the queue caps, and the flush cadence (`AGENT_TRACING_FLUSH_INTERVAL`, default `10s`; `AGENT_TRACING_FLUSH_MAX_EVENTS`, default `500`; `AGENT_TRACING_CHUNK_MAX_BYTES`, default `4194304`).

The complete variable list, including correlation, propagation and export settings, is in `config/agent_tracing.go` until the Agent Call Tracing guide is published.

### Spend Anomaly Detection
Flags spend that runs well above a scope's usual level (TAS-64), in Community and Enterprise Edition. On by default. Invalid values log a warning at start-up and fall back to the default.

*   Enable (`SPEND_ANOMALIES_ENABLED`): default `true`. With `false`, nothing is rolled up or evaluated, the spend anomaly API routes answer `404`, and `/common/system` reports `feature_spend_anomalies: false`, which hides the admin page.
*   Notifications (`SPEND_ANOMALIES_NOTIFICATIONS`): default `true`. `false` stops in-app and email notifications for anomalies; the events are still published to plugins and webhooks.
*   Test harness (`SPEND_ANOMALIES_TEST_HARNESS`): default `false`. For QA and development only, never in production: it adds an endpoint that evaluates at a given instant and stops the background evaluation, so runs are deterministic.

### LLM Performance Analytics
Hourly performance rollups (TTFT, output speed, end-to-end latency, gateway overhead and error rates per LLM, model and router; TAS-135), in Community and Enterprise Edition. The leader replica recomputes them every minute from the chat records and proxy logs. On first start it backfills end-to-end latency and errors for the retention period in the background; TTFT, output speed and the overhead breakdown are recorded from the upgrade on. Invalid values (not a number, or below 1) log a warning at start-up and fall back to the default.

*   Retention (`PERFORMANCE_ROLLUP_RETENTION_DAYS`): default `35`. How long the hourly rollups are kept, and how far back the performance views and their date pickers reach.
*   Minimum samples (`PERFORMANCE_MIN_TAIL_SAMPLES`): default `10`. A percentile p is shown only with at least this many ÷ (1 − p) samples (by default p50 20, p90 100, p95 200, p99 1,000); below that the views show "Not enough data (n = …)".
*   Minimum output tokens (`PERFORMANCE_MIN_OUTPUT_TOKENS`): default `10`. Requests with fewer output tokens are left out of output speed.

A setting applies to hours rolled up after the change; hours already rolled up keep their values. See [LLM Performance](./llm-performance.md) for the views these settings drive.

### Data Retention
How long chat records, proxy logs and compliance events are kept is stored in the database and has no environment variables. By default everything is kept. The period of chat records and proxy logs must be at least `PERFORMANCE_ROLLUP_RETENTION_DAYS` plus one day, 36 days by default. For chat records, other features can need more. See [The shortest period](./data-retention.md#the-shortest-period).

### Message Queue Configuration
*   Queue Type (`QUEUE_TYPE`): `inmemory` (default), `nats`, or `postgres`
*   Buffer Size (`QUEUE_BUFFER_SIZE`): Default 100

### Chat Interface

| Variable | Default | Description |
|----------|---------|-------------|
| `CHAT_UI_V2_ENABLED` | `true` | Serve the assistant-ui based chat pages and the v2 per-turn chat API. Set to `false` to fall back to the previous chat pages and the v1 SSE API. |
| `CHAT_SESSION_IDLE_TTL` | `10m` | How long an idle chat or agent session stays in memory between turns (Go duration). Keep it short with NATS or PostgreSQL queues, which hold a connection per live session. |

### NATS Configuration (when QUEUE_TYPE=nats)
*   **Connection**: `NATS_URL`, `NATS_STORAGE_TYPE`, `NATS_RETENTION_POLICY`
*   **Authentication**: `NATS_USERNAME`/`NATS_PASSWORD`, `NATS_TOKEN`, `NATS_CREDENTIALS_FILE`
*   **Security**: `NATS_TLS_ENABLED`, `NATS_TLS_CERT_FILE`, `NATS_TLS_KEY_FILE`
*   **Performance**: `NATS_MAX_AGE`, `NATS_MAX_BYTES`, `NATS_ACK_WAIT`

For detailed NATS configuration options, see the [NATS Configuration Guide](./nats-configuration.md).

Refer to the **Configuration Options** detailed within the [Installation Guide](./deployment-helm-k8s.md) for specifics on setting these values during the deployment process.

## 6. Namespace Support (Enterprise)

> **Note:** Namespace support is an **Enterprise Edition** feature for hub-and-spoke deployments.

Namespaces allow you to partition resources across distributed deployments, enabling multi-tenant or geographically distributed architectures.

### What Are Namespaces?

> **Edition Note:** Community Edition supports a **single namespace** only. Enterprise Edition supports multiple namespaces for multi-tenant and geographically distributed deployments.

A namespace is a logical grouping that isolates resources within a Tyk AI Studio deployment. Resources that support namespaces include:

*   **LLM Configurations** - Partition LLM access by region or tenant
*   **Apps** - Scope applications to specific namespaces
*   **Filters** - Apply different filter policies per namespace
*   **Plugins** - Deploy plugins to specific edge instances
*   **Model Routers** - Configure routing rules per namespace
*   **Agent Configs** - Scope AI agents to namespaces

### Hub-and-Spoke Architecture

In enterprise deployments, Tyk AI Studio supports a hub-and-spoke model:

*   **Hub (Control Plane):** Central Tyk AI Studio instance managing configuration, policies, and analytics
*   **Spoke (Edge Instances):** Distributed Microgateway instances processing requests locally

Namespaces enable the hub to push configuration to specific edge instances, allowing:

*   **Regional Compliance:** Keep data processing within specific geographic regions
*   **Multi-Tenancy:** Isolate resources between different teams or customers
*   **Distributed Processing:** Route requests to the nearest edge instance

### Configuration

When creating resources (LLMs, Apps, Filters, etc.), you can specify a `namespace` field to associate them with a specific edge instance or group of instances.

```json
{
  "name": "OpenAI Config - EU",
  "vendor": "openai",
  "namespace": "eu-west-1",
  ...
}
```

Edge instances register with the hub using their namespace identifier, and only receive configuration relevant to their namespace.

## 7. Enable the Plugin Marketplace

The Plugin Marketplace lets you browse and install community plugins directly from the admin UI. It is enabled by default (`MARKETPLACE_ENABLED=true`), but requires the `AI_STUDIO_OCI_CACHE_DIR` environment variable to be set. **Without it, the Marketplace page will appear empty.**

Set this variable in your deployment configuration:

| Deployment Method | Where to Set |
|---|---|
| Docker Compose | Add `AI_STUDIO_OCI_CACHE_DIR=./data/cache/plugins` to your `studio.env` |
| Helm / Kubernetes | Set `config.ociCacheDir: "./cache/plugins"` in your values file |
| Bare Metal / VM | Add `AI_STUDIO_OCI_CACHE_DIR=/opt/tyk-ai-studio/cache/plugins` to `/etc/default/tyk-ai-studio` |

Restart AI Studio after making this change. On startup, the marketplace service will automatically sync the default plugin index.

## Next Steps

With the initial configuration complete, you can now:

*   Explore [User Management](./user-management.md) to create users and groups.
*   Set up [Tools](./tools.md) for external API integration.
*   Configure [Data Sources](./datasources-rag.md) for RAG.
*   Define [Filters](./filters.md) for custom request/response logic.
*   Try out the [Chat Interface](./chat-interface.md).
