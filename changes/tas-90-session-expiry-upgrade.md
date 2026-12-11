---
section: upgrade
group: Console and management API
---
- **Everyone signs in again after the upgrade.** Browser sessions opened before the upgrade have no stored end time, so Studio refuses them, and every user signs in once more. API keys are not affected.
