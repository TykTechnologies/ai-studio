---
section: fixes
group: Gateway
---
- **Usage is recorded for more answers.** Recorded spend can rise after the upgrade, and these calls now count toward budgets:
  - **Streams on the routes for calls that are not streamed**, such as Bedrock's `converse-stream` on `/llm/rest/`, are charged as streams.
  - **Bedrock's `invoke-with-response-stream`** is charged from the usage Bedrock reports, including Amazon Nova's cached tokens. A completed call is logged with status 200.
  - **Calls whose client disconnects early** are logged and charged if part of the answer had gone out. The charge may be an estimate.

  Embedded gateway and Microgateway. See [Large answers and early disconnects](docs/site/docs/budgeting.md#large-answers-and-early-disconnects).
