---
section: upgrade
group: Guardrails and filters
---
- **Filter scripts that call `tyk.llm` may need a different LLM** (TAS-94). A call to an LLM outside the filter's Workspace (and not in Default), an inactive one, or one with a lower privacy score than the data being screened now fails with `tyk.llm: this LLM is not available to this filter (it must be active, in the filter's Workspace or the Default one, and have a privacy score at least that of the LLM the filter is screening)`. With `return_errors: true` the script gets that as an error value. Otherwise the script stops: a request filter blocks and a response filter lets the response through. Check each script's LLM IDs before upgrading, and use the filter's **Test** button to see the result.
