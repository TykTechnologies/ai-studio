---
section: new
group: Console and management API
---
### Your own categories for the context of coding agents

The context ledger sorts context into the categories of a taxonomy. You can now fork AI Studio's taxonomy, add categories and publish your version (TAS-104, Enterprise). A new version applies to new traffic; past sessions keep their categories.

Added categories are filled by a classifier: a decision model you choose under **Settings → Context ledger**. It is off by default. **It gets text from the calls of coding agents, including what developers write,** but only from calls to model providers whose privacy score is not higher than its own. A provider without a score counts as 0, so its content may go to any classifier: set the scores first. The page shows an estimate of the most it can cost, and you can have it asked about a sample only. No request waits for it. See [Taxonomies and Classifier Model](docs/site/docs/context-ledger-taxonomies.md).
