---
section: fixes
group: Guardrails and filters
---
- **Filter scripts see the prompts of more requests.** `input.messages` was always empty for Amazon Bedrock, Hugging Face, Google's Interactions API and prompt endpoints such as Ollama `/api/generate`, and left out inline documents and Google's `system_instruction`. Scripts now see that text, so an existing script may block or redact requests it used to miss. Tool calls and thinking are still not shown. Messages a script returns are written back in place, so tools and images are kept unless the script adds or removes messages. Tool results and attachments that used to be dropped now reach the vendor: see the upgrade notes. See [What `input.messages` holds](docs/site/docs/filters.md#input-messages).
- **A request is refused if a filter script's change to it would be lost.** Until now, some requests were sent with the text a script had removed, for example when it redacted a prompt and also added a message on Ollama `/api/generate`. They now get status 400 with the reason `script_edit_not_applied`, and the log and a compliance event name the filter.
