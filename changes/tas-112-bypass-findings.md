---
section: new
group: Console and management API
---
### Find coding agents that are used without the gateway or its policy

The new page **Agents > Bypass findings** (TAS-112, Enterprise Edition) shows who seems to use a coding agent directly with its vendor, which keys at a vendor nobody has confirmed, whose sign-ins come without the policy that applies to them, and who uses a version you don't accept. AI Studio looks once a day. The first two need a connector for the vendor. Administrators are notified, and webhooks can subscribe to `agent.governance.bypass_finding.opened`.

A finding is something to check, not proof: calls with an App key don't say who made them, so their developers can have a finding although they used the gateway. The page counts those calls separately. No finding doesn't prove that nobody goes around the gateway. See [Bypass Findings](docs/site/docs/coding-agent-bypass-findings.md).
