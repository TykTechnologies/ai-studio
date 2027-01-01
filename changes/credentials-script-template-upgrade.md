---
section: upgrade
group: Guardrails and filters
---
- **Edit filters made from the "block credentials" script template.** An upgrade doesn't change saved scripts. If a filter was made from the template **Built-in library: block credentials**, its script fails on every user message that holds no credential, and the request is refused unless the filter is log-only. Open the filter and replace this line:

  ```tengo
  findings = append(findings, tyk.detect(msg.content, ["secrets"])...)
  ```

  with these:

  ```tengo
  for f in tyk.detect(msg.content, ["secrets"]) {
      findings = append(findings, f)
  }
  ```

  Or load the template again after the upgrade, if you made no changes of your own. The template checks user messages only.

  Any other script that adds the result of `tyk.detect` with `...` fails in the same way and needs the same change: loop over your own `tyk.detect(...)` call, and keep its text and categories as they are.
