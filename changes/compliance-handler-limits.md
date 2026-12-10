---
section: security
group: Console and management API
---
- **Compliance endpoints limit date ranges and list sizes, and a failed export no longer returns internal error text** (Enterprise; API behavior change). The Compliance overview endpoints now answer 400 when `start_date` is after `end_date` or when the range spans more than 366 days. The violations and high-risk apps lists return at most 500 rows; a larger `limit` is capped. A failed export answers with a generic error and logs the details on the server, instead of returning the database error text.
