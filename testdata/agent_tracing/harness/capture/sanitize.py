"""Turn capture.jsonl into committed fixtures: one JSONL per harness, version and API.

Usage: sanitize.py <capture.jsonl> <out_dir>
"""
import json
import os
import re
import sys

src, out_dir = sys.argv[1], sys.argv[2]

DROP_HEADERS = {'content-length', 'accept-encoding', 'connection'}
SECRET = re.compile(r'^(authorization|x-api-key|api-key|x-goog-api-key|proxy-authorization|cookie|openai-organization|openai-project|chatgpt-account-id|x-amz-security-token|x-amz-credential)$', re.I)
DEVICE = re.compile(r'(\\*"device_id\\*":\s*\\*")[0-9a-f]{64}')
ACCOUNT = re.compile(r'(\\*"account_uuid\\*":\s*\\*")[^"\\]*')
# Codex: a stable per-install id in X-Codex-Turn-Metadata and client_metadata.
INSTALL = re.compile(r'(\\*"(?:x-codex-)?installation[_-]id\\*":\s*\\*")[0-9a-fA-F-]{36}')
# OpenCode v2: a stable id per project directory.
PROJECT = re.compile(r'("X-Opencode-Project": ")[0-9a-f]{40}')
# OpenCode v1 on OpenAI puts the host's kernel release in the User-Agent.
KERNEL = re.compile(r'(opencode/[0-9.]+ \(linux )[^;)]+')

# Claude Code auto mode: every id in body.safeguards, whatever its format, as
# their origin is unknown (16 and 32 hex characters so far).
# Numbered, so equal ids stay equal within a run of this script.
SAFEGUARD_ID = re.compile(r'"id": "([^"]+)"')
safeguard_ids = {}


def number_safeguard_ids(body):
    if not isinstance(body, dict) or 'safeguards' not in body:
        return body
    number = lambda m: '"id": "<safeguard_id:%d>"' % safeguard_ids.setdefault(m.group(1), len(safeguard_ids) + 1)
    return {**body, 'safeguards': json.loads(SAFEGUARD_ID.sub(number, json.dumps(body['safeguards'])))}


# Label prefix -> fixture. Update the versions before a new capture.
groups = {
    # Before 'cc-': the first match wins.
    'cc-I': 'claude-code-2.1.358/instructions.jsonl',
    'cc-L': 'claude-code-2.1.358/sessions.jsonl',
    'cx-L': 'codex-cli-0.180.0/sessions.jsonl',
    'oc-L': 'opencode-2.7.0/sessions.jsonl',
    'cx-I': 'codex-cli-0.180.0/instructions.jsonl',
    'cc-': 'claude-code-2.1.355/anthropic-messages.jsonl',
    'cx-oai-': 'codex-cli-0.179.0/openai-responses.jsonl',
    'cx-bedrock-': 'codex-cli-0.179.0/bedrock-responses.jsonl',
    'oc-v1-ant-': 'opencode-1.19.6/anthropic-messages.jsonl',
    'oc-v1-oai-': 'opencode-1.19.6/openai-responses.jsonl',
    'oc-v2-ant-': 'opencode-2.6.6/anthropic-messages.jsonl',
    'oc-v2-oai-': 'opencode-2.6.6/openai-responses.jsonl',
    'gs-ant-': 'goose-1.64.0/anthropic-messages.jsonl',
    'gs-oai-': 'goose-1.64.0/openai-responses.jsonl',
    'cp-ant-': 'copilot-cli-1.0.129/anthropic-messages.jsonl',
    'cp-oai-': 'copilot-cli-1.0.129/openai-responses.jsonl',
    'oc-v1-gem-': 'opencode-1.19.6/google-generate-content.jsonl',
    'oc-v2-chat-': 'opencode-2.6.6/openai-chat.jsonl',
    'oc-v2-gem-': 'opencode-2.6.6/google-interactions.jsonl',
    'gs-gem-': 'goose-1.64.0/google-generate-content.jsonl',
    'cp-chat-': 'copilot-cli-1.0.129/openai-chat.jsonl',
}
files = {}


def scrub(s):
    s = DEVICE.sub(r"\1<device_id:sha256>", s)
    s = INSTALL.sub(r"\1<installation_id>", s)
    s = PROJECT.sub(r"\1<project_id>", s)
    s = KERNEL.sub(r"\1<kernel>", s)
    return ACCOUNT.sub(r"\1<account_uuid>", s)


for line in open(src):
    r = json.loads(line)
    # Keep the inference calls and the WebSocket handshakes for them.
    if r['method'] != 'POST' and r.get('status') != 101:
        continue
    target = next((v for k, v in groups.items() if r['label'].startswith(k)), None)
    if target is None:
        continue
    headers = {}
    for k, v in sorted(r['headers'].items()):
        if k.lower() in DROP_HEADERS:
            continue
        headers[k] = '<redacted>' if SECRET.match(k) else v
    rec = {
        'seq': r['seq'],
        'run': r['label'],
        'method': r['method'],
        'path': r['path'],
        'status': r.get('status'),
        'headers': headers,
        'body': number_safeguard_ids(r.get('body')),
    }
    for k in ('usage', 'upstream_tools_dropped', 'start_ms', 'end_ms', 'response_tool_ids'):
        # The first call starts at 0.
        if r.get(k) or (k in ('start_ms', 'end_ms') and r.get(k) is not None):
            rec[k] = r[k]
    files.setdefault(target, []).append(scrub(json.dumps(rec, sort_keys=True)))

for target, lines in files.items():
    path = os.path.join(out_dir, target)
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'w') as f:
        f.write('\n'.join(lines) + '\n')
    print(path, len(lines))
