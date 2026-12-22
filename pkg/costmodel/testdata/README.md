# Cost model fixtures

Everything here is synthetic: no captured traffic, customer data or
credentials.

- `sessions/*.turns.gz`: the five 30-turn agent sessions of the Prompt
  Compressor plugin (`plugins/prompt-compressor/testdata/corpus/sessions` in
  ai-studio-community-plugins, commit 8b2ce770ac75), copied unchanged. The
  plugin's corpus README describes them.
- `plugin_golden.json`: what the plugin's own code gives for each session
  (`replaySession` in `internal/eval`, `compress.EstimatorFor`), at 400 output
  tokens a turn and its default prices. `recorded` is the bodies as they
  are; `truncated` has every tool result cut to 600 bytes. The tests hold this
  package to these numbers, so do not regenerate the file from this package.
  The entry with `first_turns` is the start of a session, short enough for CI
  to count with the real tokenizer.
