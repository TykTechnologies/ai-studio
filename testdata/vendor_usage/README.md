# Vendor usage APIs: example answers

Answers of the usage and cost APIs of Anthropic, OpenAI, GitHub Copilot and Grok Build, collected on 2026-12-29 (bead `midsommar-clean-p9x9.47`, TAS-112). They are for the tests of the connectors that read these APIs (beads .15, .16, .58 and .59).

**Every name, email, id, token, amount and count in these files is made up.** The files were built from invented values and then compared with the real answers by field names and types only. When you add a file, do the same: do not edit a real answer.

Each file is one request and its answer:
- `source`: where the shape comes from. `recorded`: seen in a real answer. `published example`: copied from the vendor's example. `from the docs`: built from the vendor's description, because there was no example or no real answer.
- `verified`: `true` only for `recorded`.
- `recorded`: the day on which the real answer was seen. Files that were not recorded don't have it.
- `docs`, `note`: the vendor's page, and anything that differs from the real answer.
- `request`, `response`: `request.path` is a path on the vendor's API. In the files for the Copilot report download it is a whole URL, because the download is on another host. `response.body` is the JSON body; `response.body_text` is used when the body is not one JSON document.

| Folder | Checked against the real service |
|---|---|
| `anthropic` | Yes, except 429 |
| `openai-platform` | Yes, except 429. `usage-day.json` and `costs-day.json` are published examples without groups; the `-grouped-day` files have the shape that was seen. |
| `github-copilot` | Yes, except 429, seat paging and AI credit rows |
| `grok-build` | No: no team key |
| `chatgpt-codex` | No: no workspace admin key |

## Anthropic

Two APIs report Claude Code use. Use the newer one.

**Usage and Cost Analytics API**: `GET /v1/organizations/analytics/cost` and `/usage` ([guide](https://platform.claude.com/docs/en/manage-claude/usage-cost-analytics-api)).

- **Headers:** `x-api-key`, `anthropic-version`, `anthropic-beta: analytics-usage-cost-2026-08-24`. Without the beta header the answer is 401 "x-api-key header is required", although the key is fine (seen).
- **Keys:** an organisation-scoped personal key (`sk-ant-usr`) works, and a workspace model key gets 401 (both seen). Admin keys (`sk-ant-admin`) work according to the docs; not tried. Claude Enterprise needs its own key with `read:analytics` (docs).
- **Claude Code:** filter with `products[]=claude_code`. The product is set per request, not per key: one key had rows for several products (seen). How Anthropic decides is not documented.
- **User:** `actor` is a `user_actor` (`user_id`, `email_address`, `name`) for a key linked to a person, or an `api_actor` with only `api_key_id` (both seen). It can also be a service account, or null (docs).
- **Grouping:** a field in `group` is filled only if the request asks for it with `group_by[]`; otherwise it is null (seen).
- **Cost:** a decimal string in **cents**, with `currency`.
- **Paging:** `limit` 1 to 1000, `has_more`, and `next_page` sent back as `page` with the same parameters. Changed parameters give 400 (seen); an expired cursor gives 410 (docs).
- **Range:** at most 31 days per request, nothing before 2026-01-01 (both seen).
- **Delay:** usually within 4 hours, up to 24; amounts can change until about 7 days after the month ends (docs). `data_refreshed_at` is in every answer.
- **Rate limit:** 60 requests a minute per organisation (seen in the headers).
- **Beta:** it can change or be removed.

**Older Claude Code Analytics API**: `GET /v1/organizations/usage_report/claude_code?starting_at=YYYY-MM-DD` (`claude-code-day.json`, `claude-code-empty-day.json`). One UTC day per call, amounts in whole cents, several records per person and day. It was missing most of the days on which the newer API showed Claude Code use. It adds only activity counts such as sessions, lines and commits. Never add its tokens or cost to the newer API's: they are the same use.

No Anthropic API was found that reports the price of a Claude seat.

## OpenAI API Platform

`GET /v1/organization/usage/completions` and `/v1/organization/costs`, with `Authorization: Bearer <admin key>`.

- **Key:** a project key gets 403, with `error` as a string; an invalid key gets 401, with `error` as an object (both seen).
- **User:** `user_id`; `/v1/organization/users` turns it into an email address. It is paged with `after`, the `last_id` of the page before. A row can have a user who is not in that list (seen); its `user_email` in the costs is null.
- **Codex:** no field separates Codex from other API use.
- **Cost:** in currency units, **not cents**, as a JSON number that can have an exponent, such as `1e-05` (seen). There is a row for each `line_item`, although the request does not group by it (seen).
- **Paging:** `limit` counts time buckets, not rows. `has_more`, and `next_page` sent back as `page`. A bucket without use has empty `results`.
- **Range:** 31 daily buckets per request for usage, 180 for costs.
- **Delay:** not documented. Two small Codex runs were not in the report 17 minutes later, and a day later there was use in it.
- **Rate limit:** not documented, and no rate-limit headers were seen.

## GitHub Copilot

- **Usage per user:** `GET /orgs/{org}/copilot/metrics/reports/users-1-day?day=YYYY-MM-DD` answers with signed download links that are valid for one hour. Fetch them **without** the `Authorization` header. The file has one JSON object per line (`users-1-day-report.json`).
- **Empty day:** **204 without a body**, for a day without use and for a day that is not ready yet. The two look the same.
- **User:** `user_login` and `user_id`; there is no email address.
- **Cost:** `ai_credits_used` per user. Seats are in `GET /organizations/{org}/settings/billing/usage` with product `copilot`: one row per day for the whole organisation, without user or currency. That answer also has rows of other GitHub products, with repository names: keep only `copilot`.
- **Seat holders:** `GET /orgs/{org}/copilot/billing/seats`, paged with `page`, `per_page` and the `link` header.
- **Delay:** complete within two full UTC days after the day ends (docs). One year of history.
- **Errors:** a missing permission gives **404**, not 403 (seen). The download host answers a bad link with 403 and XML (seen).
- **Rate limit:** 5000 requests an hour (seen in the headers).

## Grok Build (not verified)

From the [Admin API docs](https://docs.grok.com/build/agents-window/account/teams/admin-api.md). The host is `api.cursor.com`, with Basic auth and the team key as the user name.

- **Usage:** `POST /teams/daily-usage-data`, at most 30 days, 20 requests a minute. Users have `email` and `userId`. It has no cost. `subscriptionIncludedReqs`, `usageBasedReqs` and `apiKeyReqs` together are all requests; without `page` only active users are in the answer. Whether `endDate` is included is not documented.
- **Cost:** `POST /teams/spend`. Without dates it gives the total for the current billing cycle. With `startDate` and `endDate` (exclusive, at most 31 days) it gives the total for that window, so a one-day window gives a daily figure. `spendCents` is on-demand use only. Its `userId` is not the one of the usage, so join by `email`; two members can have the same one.
- **Terminal:** whether use of the `grok` terminal is included is not documented.

## ChatGPT and Codex workspaces (not verified)

From the [migration guide](https://learn.chatgpt.com/docs/enterprise/analytics-api-migration.md). `GET https://api.chatgpt.com/v1/analytics/workspaces/{id}/usage`, with a workspace admin key that has `enterprise.analytics.usage.read`.

- **User:** one row per user and UTC day; `user_id` is stable, `actor.email` can be null.
- **Codex:** entries in `clients[]` whose id starts with `CODEX_`.
- **Cost:** `credits` and `cost_usd` are separate fields.
- **Paging:** `limit` up to 30000, and `next_page` sent back as `page`.
- **Delay:** recent days can still change, so read them again.
- **Older API:** `/v1/analytics/codex/workspaces/{id}/usage` is being retired. OpenAI's guide gives no date.
