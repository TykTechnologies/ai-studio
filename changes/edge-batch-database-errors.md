---
section: fixes
group: Edges and control plane
---
- **Usage from Microgateways is no longer lost when the database has a problem.** When a disk error, a full disk or a lock hit Studio's database while it stored the usage, logs, compliance events or tool calls of a Microgateway, the rows were left out though the Microgateway was told that they were stored. Studio now stores nothing of such a batch, and the Microgateway sends it again. A single row that the database can never take is still left out, and logged.
