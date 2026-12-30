# Vendor Usage (TAS-112, Enterprise)

Connectors import what the vendors of coding agents report about use and cost, for each person or key and UTC day. This covers use that doesn't go through a gateway. The figures are stored, but no page or route returns them yet. User documentation: [Vendor Usage](../docs/site/docs/coding-agent-vendor-usage.md).

## Parts

| Part | Where |
|---|---|
| Vendors and their APIs | `services/vendorusage`: `vendor.go` (the list and what each vendor defines), `anthropic.go`, `openai.go` (two connectors) |
| Requests | `client.go`: rate, retries, no redirects, the [outbound policy](../docs/site/docs/proxy.md#outbound-network-policy), errors without URL or key |
| Import | `import.go`: started by `pkg/studio` on every replica, runs on the leader only |
| Matching to Studio users | `match.go`: by email address, in memory; imported rows hold no user ID. Not used yet |
| API and UI | `api/vendor_connector_handlers.go`, `ui/admin-frontend/src/admin/pages/VendorUsage.js` |
| Tables | `vendor_connectors`, `vendor_usage_days` (`models/vendor_usage.go`); `vendor_identities` and `vendor_seat_prices` are there but not used yet |

## Rules

- **A day is stored whole or not at all.** A day is one transaction that replaces its rows. An answer with an unexpected shape, an unknown kind of token or a row that came twice stops the run with an error. So a day without rows between the connector's creation and `imported_through` is one for which the vendor reported no use (`Known`).
- **Runs:** the leader looks once a minute. A connector is due on each new UTC day, and an hour after a run that failed or didn't reach yesterday. A run takes at most 30 minutes; the next one goes on from there. New days come first, then those the vendor can still correct.
- **NULL is "not reported", never zero.** Costs are whole nano units (1e-9) of their currency and are never converted. ChatGPT credits are the currency `credits`.
- **Apart from the gateway's own figures:** nothing enters `llm_chat_records`, budgets or spend anomalies.
- **Keys** are encrypted with `TYK_AI_SECRET_KEY` and never returned. `$SECRET/NAME` needs `secrets` read. Settings are stored in clear, so a value that looks like a credential is refused.
- **Matching:** two accounts whose addresses differ only in case match nobody. If an earlier account with the same address was deleted, the days up to its deletion match nobody, so they never go to the new account.

## Add a vendor

Add a `Vendor` to `vendors` in `vendor.go`, with `Fetch` and `Test`, and invented example answers in `testdata/vendor_usage`. Say in `Notes` what the vendor can't report, and whether the connector was checked with a real account.
