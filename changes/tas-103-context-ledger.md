---
section: new
group: Console and management API
---
### See what the context of coding agents is made of

The context ledger records, for each call of a coding agent, how many tokens and how much money went into the system prompt, tool definitions, files, command output, MCP results and other kinds of content, and how much of it was sent again in later calls (TAS-103, Enterprise). It stores no content. Hub-managed Microgateways record it after the response, so no request waits for it.

It is off by default. Switch it on under **Settings → Context ledger** and push the configuration to your Microgateways. Before you do, plan the disk space: about 9.5 GB a day for 10,000 developers with 500 calls each. See [Context Ledger](docs/site/docs/context-ledger.md).

The detailed records are removed after 7 days by default. To keep them longer, AI Studio can archive them as Parquet files in an S3 bucket first. You set this up in the API.
