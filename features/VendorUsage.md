# Vendor Usage (TAS-112, Enterprise)

Connectors import what the vendors of coding agents report about use and cost, for each person or key and UTC day. This covers use that doesn't go through a gateway. [Bypass findings](#bypass-findings) compares them with the gateways' calls, and developer costs (TAS-116, [below](#developer-costs)) reports them. User documentation: [Vendor Usage](../docs/site/docs/coding-agent-vendor-usage.md), [Bypass Findings](../docs/site/docs/coding-agent-bypass-findings.md), [Developer Costs](../docs/site/docs/coding-agent-developer-costs.md).

## Parts

| Part | Where |
|---|---|
| Vendors and their APIs | `services/vendorusage`: `vendor.go` (the list and what each vendor defines), `anthropic.go`, `openai.go` (two connectors), `copilot.go`, `copilot_costs.go`, `grok.go` |
| Requests | `client.go`: rate, retries, no redirects, the [outbound policy](../docs/site/docs/proxy.md#outbound-network-policy), errors without URL or key |
| Import | `import.go`: started by `pkg/studio` on every replica, runs on the leader only |
| Matching to Studio users | `match.go`: by email address, in memory; imported rows hold no user ID. `identities.go`: for a vendor without addresses (`Vendor.NoEmail`, GitHub Copilot), an administrator maps the vendor's ID of the account (`vendor_identities`) |
| API and UI | `api/vendor_connector_handlers.go`, `api/vendor_identity_handlers.go`, `ui/admin-frontend/src/admin/pages/VendorUsage.js`, `components/vendorusage/VendorIdentities.js` |
| Tables | `vendor_connectors`, `vendor_usage_days`, `vendor_identities`, `vendor_seat_prices` (`models/vendor_usage.go`); `bypass_findings` (`models/vendor_usage.go`); `agent_spend_days` and `agent_spend_state` (`models/agent_spend.go`) |
| Bypass findings | `services/bypassfindings`: `sources.go` (what the vendors and the gateways saw), `findings.go` (the daily pass, storing, status), `unverifiable.go` (calls with an App key or an external token); `api/bypass_finding_handlers.go`, `ui/admin-frontend/src/admin/pages/BypassFindings.js`; notifications in `services/agentintegrity/notify.go` |
| Developer costs | `services/developercosts`: `roller.go` counts the gateways' costs, `report.go` makes the report; `api/developer_cost_handlers.go`, `pages/DeveloperCosts.js`, `components/vendorusage/SeatPrices.js` |

## Rules

- **A day is stored whole or not at all.** A day is one transaction that replaces its rows. An answer with an unexpected shape, an unknown kind of token or a row that came twice stops the run with an error. So a day without rows between the connector's creation and `imported_through` is one for which the vendor reported no use (`Known`).
- **Runs:** the leader looks once a minute. A connector is due on each new UTC day, and an hour after a run that failed or didn't reach yesterday. A run takes at most 30 minutes; the next one goes on from there. New days come first, then those the vendor can still correct.
- **NULL is "not reported", never zero.** Costs are whole nano units (1e-9) of their currency and are never converted. ChatGPT credits are the currency `credits`.
- **Apart from the gateway's own figures:** nothing enters `llm_chat_records`, budgets or spend anomalies.
- **Keys** are encrypted with `TYK_AI_SECRET_KEY` and never returned. `$SECRET/NAME` needs `secrets` read. Settings are stored in clear, so a value that looks like a credential is refused.
- **One connector per account:** two would count everything twice. If a setting names the account (`Field.Account`: Copilot, ChatGPT workspace), `onlyOne` refuses a second connector for it, and `SameAccount` finds those from before for the warning. For the other vendors, it refuses a key that another connector has, and a second connector needs `another_account`; there is no warning. If the account of a connector changes, `imported_through` goes back to before the days that can still change (`Corrected`). They are read as new ones, without `Vendor.Keep`, and earlier days stay as they are. Keys are compared by value, and neither a key nor a fingerprint of it is returned or logged.
- **Matching:** two accounts whose addresses differ only in case match nobody. If an earlier account with the same address was deleted, the days up to its deletion match nobody, so they never go to the new account.

## Developer costs

- **Gateway costs per user, UTC day and currency** are counted from `llm_chat_records` into `agent_spend_days` (schema 111) on the leader, every 10 minutes. Only calls with an agent type count (`agentCallSQL`). A day with new records is counted again as a whole and replaced, so late records and repeated runs give the same rows. The cursor passes a record only after two cycles, because one with a lower ID can be committed later.
- **The past** is counted newest day first. After each day the roller rests four times as long as that day took, at most a minute. A price recalculation starts this again. `agent_spend_state` says how far it is, and the page shows it. 400 days are kept, which is also the longest report.
- **No budget and no anomaly detection reads it.** Nothing from vendors is written to `llm_chat_records`.
- **The total** is the gateways' costs plus what vendors bill (`Billed`). Costs that a vendor reports for API keys (`Vendor.APICost`) are shown but not in the total: a gateway's own key can be among them.
- **Seat prices** (`vendor_seat_prices`) are for vendors with `Vendor.SeatPrice`. Each user who was active at the vendor in the month gets one seat's price, the rest is `unused_seats`. With `Vendor.SeatNote` (Anthropic), all of it is: the vendor's reports don't tell who uses a seat. `Share` divides in whole nano units, so the parts always add up to the amount.
- **Copilot costs** (`copilot_costs.go`, setting `costs`, off by default) are the organization's amounts of a day, divided among the seat holders and by the credits used. GitHub lists only today's holders. So when a day with seat costs is read again, the stored holders keep their shares, scaled to the corrected amount (`Vendor.Keep`). Only a day without stored seat costs is divided among today's. Somebody without a stored share, whose plan GitHub billed later, gets what was read for them, and the others share the rest. Their products (`models.VendorCostProducts`) are no use: they don't count as activity. Turning the setting off keeps imported costs, except those of the days that are read again (`Corrected`).
- **Copilot features without amounts** (`copilotFlags`) are stored as one product per feature, such as `copilot_cloud_agent`, only for users without prompts, requests, tokens and credits that day.
- **A deleted user's gateway costs stay** in `agent_spend_days`, as their chat records do, and are shown together as deleted users. Vendors' rows match live users only, so those of a deleted user are listed under the vendor's address or user name.

## Bypass findings

- **The pass** runs on the leader once per UTC day, an hour later again if it failed, over the last 7 whole days. Looking at a day twice changes nothing: a finding is one row per type, vendor, actor and agent type, or per user without an actor.
- **`not_on_gateway`, `unknown_key`** come from `vendor_usage_days`, without the days before the connector was made and without `models.VendorCostProducts`. A user with a call of that agent type on the day (`identity_user_id`, never the App's owner) is not reported. For a product whose calls the gateway doesn't detect (`vendorusage.Product.Detected`), any call of the user counts. An actor that an administrator marked as the gateway's own is left out.
- **`unverified_policy`** counts only calls with a coding agent's sign-in (`agent_type_source` `token`), and only when a published policy certainly was due: every sign-in the user has with that agent has one, and the client had the time to fetch it (`models.PolicyFetchDeadline`). Assignments and teams have no history, so what isn't certain is left out.
- **`old_client`** are calls with an `agent_version_flag` and a verified user.
- **Status:** `acknowledged` opens again after more than 30 days without it, for another policy pack, or if it had a user and now has another one or none (a user's address changed, or an administrator changed or removed the mapping). If it gets its first user it keeps its status, as it is the same account at the vendor, unless it began in the time of a deleted user with that address. An acknowledged key stays known. `gateway` never opens.
- **Users:** matched as for the rest of vendor usage. Findings about a user are deleted with the user.
- **Event:** `agent.governance.bypass_finding.opened`, payload `BypassFindingV1`, through the governance outbox in the transaction that opens the finding. It has IDs, and neither the vendor's address nor the key.
- **Calls that can't have a verified policy** (App key, user's key, external token) are no findings. `UnverifiableCounts` counts them per agent type, in the background, once a day on each replica, when somebody asks.
- **Access:** `vendor-usage` read and write. Names of Studio users need `users` read; the actor is the vendor's data and is shown to every reader.

## Add a vendor

Add a `Vendor` to `vendors` in `vendor.go`, with `Fetch` and `Test`, its products to `products.go`, and invented example answers in `testdata/vendor_usage`. Say in `Notes` what the vendor can't report, and whether the connector was checked with a real account.
