---
section: upgrade
group: Guardrails and filters
---
- **Check scripts that return `messages`.** On Anthropic, Google, OpenAI chat and Ollama chat requests, such a script used to drop tool calls, images and files from the request, and on Anthropic and Google also tool results, base64 documents and thinking. They now reach the vendor, and the script is not shown them. If they may hold text that must not leave, do one of these:

  - redact the request with `tyk.redact` or `tyk.redact_pattern`, which cover tool calls, tool results and text files. They don't read images, PDFs, other binary files or signed thinking;
  - block such requests with `block: true`, after checking `input.raw_input`.
- **Check scripts that add, remove or merge messages.** If the change can't be written into the request, the request is now refused with the reason `script_edit_not_applied`. Run the filter in log-only mode first to see which requests that affects.
- **Check scripts that loop over `input.context`.** `input.context` now always exists and holds `format`, `is_chat` and `is_response`. A script that loops over it sees three more keys, and a bare `if input.context` is always true. Test for the key you need instead.
