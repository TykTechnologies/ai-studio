# Compressor fixtures

Everything here is synthetic: no captured traffic, customer data or
credentials.

- `reducers/`, `level3/`, `fuzz/`: the fixtures of the Prompt Compressor
  plugin (`plugins/prompt-compressor/compress/testdata` in
  ai-studio-community-plugins, commit 8b2ce770ac75), copied unchanged.
- `plugin_golden.json.gz`: what the plugin's own code gives at that commit,
  built with Go 1.26.12. `config` holds six policies. For each of them,
  `bodies` has every body of the plugin's corpus and the last body of each
  session: hashes of the input and the output, and the report. `sessions` has
  the tokens, usage and cost of each whole session (`replaySession` in
  `internal/eval`), at bytes/4, 400 output tokens a turn and the plugin's
  default prices. The tests hold this package to these results, so do not
  regenerate the file from this package.
