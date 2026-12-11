---
section: upgrade
group: Tools
---
- **Declare the headers callers send to a tool** (TAS-91). An App, plugin or API client that sent a tool a header its OpenAPI document does not declare now has it dropped. Add the header as an `in: header` parameter of the operation, or set it in a request filter. See [Headers a caller can send](docs/site/docs/tools.md#headers-a-caller-can-send).
