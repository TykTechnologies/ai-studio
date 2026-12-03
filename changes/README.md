# Changelog fragments

Each pull request with a user-visible change adds **one new file** here instead of editing `CHANGELOG-v*.md`. Parallel PRs then never touch the same file, so they don't conflict. At release time, `make changelog-draft` combines the fragments into a draft for the release's `CHANGELOG-vX.Y.Z.md`, and the release PR deletes them.

## Format

Name the file after the change: `changes/<short-slug>.md`, for example `changes/bedrock-image-blocks.md`. Use the ticket ID in the slug if there is one (`changes/tas-43-bedrock-images.md`). Start the file with front matter:

```markdown
---
section: fixes
group: Gateway
---
- **Images and documents reach Bedrock models on the Anthropic endpoint** (TAS-43). Claude Code and other Anthropic SDK clients ...
```

- `section` (required) says where the entry goes in the release notes:

  | `section` | Heading in the release notes |
  |-----------|------------------------------|
  | `new` | What's new |
  | `security` | Security |
  | `fixes` | Fixes |
  | `upgrade` | Upgrade notes |
  | `config` | New configuration |
  | `known-issues` | Known issues |

- `group` (optional) is the subheading inside the section, as the release notes use them: `Gateway`, `Edges and control plane`, `Plugins and marketplace`, `Networking`, `Console and management API`, `Chat`, `Guardrails and filters`, `Deployment`, `Schema` and so on. Reuse an existing name when one fits.

- The body is the entry, in the release notes' style. Under `fixes`, `security`, `upgrade` and `config` it is a bullet that starts with a bold summary. Under `new` it is a `### Title` followed by a paragraph. Link to the docs page for details.

A change can have more than one fragment. For example, a new feature that changes a default needs one under `new` and one under `upgrade`. Use a suffix: `changes/<slug>.md` and `changes/<slug>-upgrade.md`.

## At release time

```bash
make changelog-draft > /tmp/draft.md
```

The draft is grouped by section and then by group, in the order above. Merge it into `CHANGELOG-vX.Y.Z.md`, edit it there (the overview, "At a glance" and "Before you upgrade" are written by hand), and delete the fragments in the same PR. The script fails on a fragment with no `section` or an unknown one.
