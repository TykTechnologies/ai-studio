# Developer Costs (Enterprise)

**Agents > Developer costs** shows what coding agents cost for each person and team. It puts two things side by side: the calls that went through your gateways, and what the vendors report and bill beside that, such as seats.

> **The vendors' costs count against no budget,** and they appear in no other report or [spend anomaly](./spend-anomalies.md). Amounts in different currencies are never converted or added: you see one amount for each currency.

## What you need

- **To read the page:** the permissions `vendor-usage` read and `analytics` read. Of the built-in roles, Owner, Administrator and Auditor have both. The page shows names and email addresses, also to somebody who may not read users, so give these permissions only to people who may see what each person costs.
- **For the vendors' costs:** a [connector](./coding-agent-vendor-usage.md) for each vendor. Without one, the page shows only the calls through gateways and the seats that you enter a price for.
- **For seats:** a [price that you enter](#enter-seat-prices), or for GitHub Copilot [a setting of its connector](#github-copilot).

## Read the page

Choose up to 400 days. The tab **Developers** lists people, **Teams** adds them up, and **Without a Studio user** has the rest. Select a team to see its developers.

| Column | What it contains | In the total |
|---|---|---|
| Through gateways | Calls of coding agents through your gateways, at the [model prices](./model-prices.md) in AI Studio | Yes |
| Seats and vendor plans | Seats, and use that a vendor bills beyond them | Yes |
| Total | Both together | |
| Vendor API keys (not in total) | What Anthropic and OpenAI report for use with their API keys | **No** |
| Credits used | A quantity in the vendor's own unit, not money | **No** |

**Why the vendors' API costs aren't in the total:** your gateway calls Anthropic and OpenAI with an API key too. The vendor's report can contain those calls, and they would count twice.

**Calls with an App's key** count for the owner of the App. If several people share a key, the owner gets the whole cost. When developers sign in, each one's calls count for themselves.

**Which team a person counts for:** the team that pays for them [now](./budgeting.md#team-budgets-enterprise), also for days before they joined it.

### See what makes up a person's costs

Select a person to see every day that was counted and imported: the source, what it is for, the amount, whether it is in the total, and requests and tokens where the vendor reports them. **Calculated** means that the amount is this person's part of what the vendor bills for everyone.

### Without a Studio user

A vendor's user belongs to the AI Studio user with the same email address. The tab **Without a Studio user** lists the costs of nobody, so that the total is complete:

| Row | Meaning |
|---|---|
| An address, user name or key, with the vendor | The vendor reports it, and no AI Studio user has it. GitHub Copilot reports user names: [say who they are](./coding-agent-vendor-usage.md#say-who-the-users-of-github-copilot-are) on the page **Vendor usage** |
| Seats without a known user | See [How a seat's cost is shared out](#how-a-seat-s-cost-is-shared-out) |
| Not assigned to a user by the vendor | The vendor names nobody |
| Calls through a gateway without a user | For example, an App without an owner |
| Deleted users | Calls through gateways of users who were deleted in AI Studio, together and without names. They stay, so that earlier totals don't change. **What a vendor reports of a deleted user is in the first row instead,** with the address or user name |

### How up to date it is

- **Calls through gateways** are counted every 10 minutes.
- **Vendors** report a day up to two days later, and can correct it afterwards.
- **After the upgrade,** AI Studio counts the earlier days in the background, newest first. It takes breaks to keep the load on the database low, so this can take hours in a large installation. Until it is done, the page says from which day on the figures are complete.
- **After prices are recalculated,** the days are counted again in the same way. Until then, the earlier ones have the costs of the old prices, and the page says so.

## Enter seat prices

Anthropic, OpenAI (for a ChatGPT workspace) and Grok Build don't report what a seat costs. Enter it on **Agents > Vendor usage**, in the section **Seat prices**. You need the permission `vendor-usage` write, and `delete` to delete a price.

| Field | Meaning |
|---|---|
| Vendor | Whose seats these are |
| From | The UTC day from which the price applies. It applies until the day of the vendor's next price |
| Price of a seat per month | Digits after the fourth decimal are rounded |
| Currency | A code of three letters, such as USD |
| Seats | How many you pay for. Enter 0 to say that they cost nothing from that day on |

The limits are 1,000,000 seats, 1,000,000,000 a month for all seats together, and days from 2020 to 2100.

A price for a day that already has one replaces it. To change the vendor or the day of a price, delete it and add another one.

If you delete a price, the vendor's earlier price applies until the next one. If there is no earlier price, the seats of those days cost nothing. **Changing or deleting a price also changes the costs of past months.** Changes are in the [audit trail](./audit-trail.md).

### How a seat's cost is shared out

**OpenAI (ChatGPT workspace) and Grok Build:**

- **Everyone who was active at the vendor in the month** counts with the price of one seat. Active means that the connector imported use of that person.
- **What is left** is listed as **seats without a known user**. Together, the parts are always the full amount.
- **If more people were active than you have seats,** they share the full amount equally.
- **Not yet checked with a real account.** The connectors and this split were made from the vendors' documentation. Compare the first month with your own list of seats.

**Anthropic:** the whole amount is listed as **seats without a known user**. Anthropic's reports don't tell who uses a Claude seat. They do name people who use Claude Code with an API key, but those may have no seat, so AI Studio gives them no part of the cost.

**Part of a month** costs its share of the days. Days in the future cost nothing yet.

## GitHub Copilot

> **Not yet compared with real Copilot costs.** This was made from GitHub's documentation. Compare the first month with GitHub's own bill before you rely on it.

GitHub reports what Copilot costs, so you enter no price. **Reading costs is off.** To turn it on, edit the GitHub Copilot connector and switch on **Also read what GitHub bills**.

**The token then needs more rights.** It needs the organization permission **Administration (read)**, which only an organization administrator can give. It lets the token read much more than costs, such as the settings and members of the organization. Without this setting, the connector works as before. Prefer a fine-grained token that is only for this organization: a classic token isn't limited to one organization, but works for all that its owner has access to. GitHub's documentation isn't clear about which tokens may read the costs. **Test** shows whether yours may.

GitHub bills the organization, not its users, so AI Studio calculates each person's part for each day:

- **Seats:** the day's amount, divided equally among the people who hold a seat of that plan.
- **AI credits:** the day's amount, divided in proportion to the credits that each person used.

What to know:

- **How far back costs go:** a new connector with the setting on starts with about the last four weeks. If you turn the setting on later, costs start with about the last week.
- **GitHub lists only today's seat holders,** so AI Studio keeps who had a part of a day's cost when it was imported. If somebody loses their seat, those days stay as they are. The days that GitHub hadn't reported yet, about the last two, are divided among the remaining holders. The same goes for the days before the first import. Somebody who got a seat after a day has no part of its cost.
- **Don't delete a connector only to add it again.** The new one imports about the last four weeks and divides all of these days among today's seat holders. Somebody who lost their seat then has no part any more, and older days are gone. To stop the import for a while, [pause the connector](./coding-agent-vendor-usage.md#pause-or-delete). To use another key, change the key of the connector.
- **If GitHub corrects the amount of a day,** each person's part changes in proportion. If your organization has seats of several plans, a correction of one plan's amount is spread over the holders of all plans.
- **Amounts are after discounts.** GitHub names no currency. AI Studio shows them as US dollars.
- **If you turn the setting off,** the costs that were imported stay, except those of the last days. These days are imported again, without costs.
- **If the token may not read the costs,** the import of this connector stops with an error that says so. Give the token the permission, or turn the setting off.

## If costs are counted twice

If two connectors read the same account of a vendor, its costs count twice.

- **GitHub Copilot and ChatGPT workspace:** AI Studio refuses a second connector for the same organization or workspace. If you have two from before, this page and **Vendor usage** show a warning that names them.
- **Anthropic, OpenAI API and Grok Build:** AI Studio can't tell which account a key is for, so **there is no warning**. If you have several connectors for one of these vendors, [check that each one is for another account](./coding-agent-vendor-usage.md#add-a-connector).

Delete all but one connector of the account. This also deletes what the others imported, so keep the one that has imported the most days.

## Personal data

The page shows costs for each person, and names people at the vendor who may have no AI Studio account. See [Personal data](./coding-agent-vendor-usage.md#personal-data) for what is stored and when it goes. AI Studio keeps the daily costs of the gateway for 400 days. Tell your data protection officer or works council before you use the page, if your organization requires that.

## API

All paths are below `/api/v1`. In the Community Edition, these routes answer 402.

| Route | Permission |
|---|---|
| `GET /analytics/developer-costs` | `vendor-usage` read and `analytics` read |
| `GET /analytics/developer-costs/entries` | `vendor-usage` read and `analytics` read |
| `GET /vendor-seat-prices` | `vendor-usage` read |
| `PUT /vendor-seat-prices` | `vendor-usage` write |
| `DELETE /vendor-seat-prices/{id}` | `vendor-usage` delete |

```bash
API=https://studio.example.com/api/v1
AUTH="Authorization: Bearer $ADMIN_API_KEY"

# December by team. group_by is developer (default), team or unmatched.
curl "$API/analytics/developer-costs?start_date=2026-12-01&end_date=2026-12-31&group_by=team" -H "$AUTH"

# What makes up the costs of one person.
curl "$API/analytics/developer-costs/entries?start_date=2026-12-01&end_date=2026-12-31&user_id=42" -H "$AUTH"

# 50 seats at 30 US dollars a month, from 1 December.
curl -X PUT $API/vendor-seat-prices -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"vendor": "anthropic", "valid_from": "2026-12-01", "price": 30, "currency": "USD", "seats": 50}'
```

`total` always covers everyone, whatever you filter by. `progress` says how far the calls through gateways are counted. A page has 25 rows unless you set `page_size`, up to 200. A smaller page doesn't make a request faster, because each one adds up the whole period: ask for a shorter period instead.

## See also

- [Vendor Usage](./coding-agent-vendor-usage.md): the connectors, and what each vendor leaves out
- [Coding Agents](./coding-agents.md): cost per session and agent
- [Cost by Repository](./coding-agent-repository-cost.md)
