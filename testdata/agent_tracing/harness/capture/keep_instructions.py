"""Put the instruction-file texts back into capture.jsonl, for sanitize.py.

Usage: keep_instructions.py <capture.jsonl> <raw.jsonl> > <capture-with-instructions.jsonl>

The proxy records every body string as its length. For the runs of
*-instructions*.sh, whose files are all synthetic, this restores the texts that
carry an instruction file or a skill. A text that is mostly the vendor's own
(the environment message of Claude Code) keeps only the working directory and
the skills of the synthetic checkout. All else stays a length.
"""
import json
import re
import sys

# The start of a text that is kept whole.
WHOLE = re.compile(r'''(
    <system-reminder>\n(Codebase\ and\ user\ instructions|Contents\ of\ |Instruction\ files\ were\ re-read)
  | Note:\ \S+(CLAUDE|AGENTS)\.md\ changed\ on\ disk
  | Base\ directory\ for\ this\ skill:
  | \#\ AGENTS\.md\ instructions\ for\ | <skill>\n | <skills_instructions>\n
  | (1\t)?(ROOT|AGENTS|SVC|API)-[A-Z]+          # a tool result: the file itself
  | Contents\ of\ /work/repo/CLAUDE\.md         # pasted by the user
)''', re.X)
PART = re.compile(r'^ - Primary working directory: .*\n|^The following skills are available .*\n|^- (?:alpha|beta): .*(?:\n|$)', re.M)


def keep(text, skeleton):
    if WHOLE.match(text):
        return text
    if not PART.search(text) or '# Environment\n' not in text:
        return skeleton
    out, at = [], 0
    for m in PART.finditer(text):
        if m.start() > at:
            out.append('<str:%d>\n' % (m.start() - at))
        out.append(m.group())
        at = m.end()
    if at < len(text):
        out.append('<str:%d>' % (len(text) - at))
    return ''.join(out)


def restore(raw, skeleton):
    if isinstance(raw, dict) and isinstance(skeleton, dict):
        return {k: restore(raw[k], v) if k in raw else v for k, v in skeleton.items()}
    if isinstance(raw, list) and isinstance(skeleton, list):
        return [restore(r, s) for r, s in zip(raw, skeleton)] + skeleton[len(raw):]
    if isinstance(raw, str) and isinstance(skeleton, str):
        return keep(raw, skeleton)
    return skeleton


requests = {}
for line in open(sys.argv[2]):
    r = json.loads(line)
    requests[r['seq']] = r['request']
for line in open(sys.argv[1]):
    r = json.loads(line)
    if r['label'].startswith(('cc-I', 'cx-I')) and isinstance(r.get('body'), dict):
        raw, body = json.loads(requests[r['seq']]), r['body']
        for part in ('messages', 'input'):
            if part in body:
                body[part] = restore(raw[part], body[part])
    print(json.dumps(r))
