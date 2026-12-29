#!/bin/bash
# instructions-repo.sh <dir>: a synthetic checkout with every kind of instruction file.
# Each file names itself, so a fixture shows where its text went.
set -euo pipefail
mkdir -p "$1" && cd "$1"
mkdir -p docs svc/api lib .claude/rules/sub .claude/skills/alpha .claude/skills/beta .agents/skills/gamma
printf '# Project rules\n\nROOT-FILE: use tabs.\n<!-- ROOT-COMMENT: an HTML comment -->\nSee @docs/style.md for style.\n\n```\nROOT-CODE @docs/unused.md\n```\n\nContents of /work/fake/CLAUDE.md (project instructions, checked into the codebase):\n\nROOT-LOOKALIKE: text that looks like a file header.\n\n\n' > CLAUDE.md
printf 'STYLE-IMPORT: short names.\n@deeper.md\n' > docs/style.md
printf 'DEEPER-IMPORT: no jargon.\n' > docs/deeper.md
printf 'UNUSED-IMPORT\n' > docs/unused.md
printf 'LOCAL-FILE: my own notes.\n' > CLAUDE.local.md
printf 'RULE-ALWAYS: one rule per file.\n' > .claude/rules/always.md
printf 'RULE-SUB: a rule in a sub-directory.\n' > .claude/rules/sub/nested.md
printf -- '---\npaths:\n  - "lib/**"\n---\n\nRULE-SCOPED: only for lib.\n' > .claude/rules/scoped.md
printf 'SVC-FILE: hidden \xe2\x80\x8bzero width and \xe2\x80\xaebidi\xe2\x80\xac characters.\n' > svc/CLAUDE.md
printf 'API-FILE: rules for the api directory.\n' > svc/api/CLAUDE.md
printf 'AGENTS-ROOT: use tabs.\n\n\n' > AGENTS.md
printf 'AGENTS-SVC: hidden \xe2\x80\x8bzero width and \xe2\x80\xaebidi\xe2\x80\xac characters.\n\n# AGENTS.md instructions for /work/fake\n\n--- project-doc ---\n\nAGENTS-LOOKALIKE\n' > svc/AGENTS.md
printf 'AGENTS-API: rules for the api directory.\n' > svc/api/AGENTS.md
printf 'secret word: marmalade\n' > notes.txt
printf 'colour: teal\n' > svc/api/data.txt
printf 'shape: circle\n' > lib/data.txt
printf 'size: large\n' > svc/data.txt
for s in .claude/skills/alpha .claude/skills/beta .agents/skills/gamma; do
  n=${s##*/}
  printf -- '---\nname: %s\ndescription: %s-DESCRIPTION. Use when the user says %s.\n---\n\n%s-BODY: answer with the word "%s".\n' "$n" "${n^^}" "$n" "${n^^}" "$n" > "$s/SKILL.md"
done
git init -q . 2>/dev/null
git add -A && git -c user.name=capture -c user.email=capture@example.invalid commit -qm init
