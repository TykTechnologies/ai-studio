---
section: new
group: Console and management API
---
### Delete old records after a set number of days

AI Studio can delete chat records, proxy logs and compliance events in the background once they are older than a period you set for each of them. Full administrators set it on **Settings > Data retention** or with the API, and confirm what it deletes. By default everything is kept. Before chat records are deleted, AI Studio adds them up into daily totals, so usage and cost reports stay the same. The Compliance overview doesn't use these totals: for deleted days it shows less, spend included. The totals have no end date and keep the user ID. Pages that list records say when older ones were deleted. Both editions, with PostgreSQL and SQLite. See [Data Retention](docs/site/docs/data-retention.md).
