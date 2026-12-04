---
section: fixes
group: Console and management API
---
- **New installs default to Claude Sonnet 5.5** (TAS-76, GitHub #1225). A brand-new instance seeds its Anthropic LLM on `claude-sonnet-5-5` instead of the retired `claude-sonnet-4-5-20250929`, so the first call after adding an API key works. The call settings catalogue and the LLM presets gain a Claude Sonnet 5.5 entry that sends no sampling parameters, and Claude models Anthropic lists as deprecated or retired (Opus 4.5, Sonnet 4.5, Sonnet 4, Opus 4, Claude 3.5 Sonnet and Haiku) move to a Legacy group. Examples and placeholders in the admin UI that named retired Claude models now name Sonnet 5.5.
