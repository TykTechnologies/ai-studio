---
section: upgrade
group: Console and management API
---
- **Existing installs keep their Anthropic default model.** Upgrading does not change any LLM, call settings or chat. An Anthropic LLM seeded by an earlier version may still point at `claude-sonnet-4-5-20250929` or an older model that Anthropic has retired, and calls to it fail with model-not-found. To move it, edit the LLM and set **Default model** to `claude-sonnet-5-5`, and pick the Claude Sonnet 5.5 call settings preset for the chats and apps that use it. On Amazon Bedrock (`bedrock-runtime`) Claude Sonnet 4.5 is still available as a deprecated model.
