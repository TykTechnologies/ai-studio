#!/bin/bash
# OpenCode v2 compaction: small context limit makes the next message compact.
D=/box/work/oc-v2-ant; cd $D; X=/box/home/oc-v2-ant
export XDG_CONFIG_HOME=$X/config XDG_DATA_HOME=$X/data XDG_CACHE_HOME=$X/cache XDG_STATE_HOME=$X/state CAPTURE_KEY=capture-dummy-key ANTHROPIC_API_KEY=capture-dummy-key OPENCODE_DISABLE_AUTOUPDATE=1 TERM=dumb
O=/opt/oc2/node_modules/.bin/opencode
sed -i "s#/L/[^/]*/#/L/oc-v2-ant-E1-compact/#g" opencode.json
S=$(python3 -I -c 'import re; print(re.search(r"ses_\w+", open("/box/work/oc-v2-ant-A1.jsonl").read()).group(0))')
$O service start 2>&1 | tail -3; sleep 5
timeout 60 $O api POST "/api/session/$S/compact" -d '{}' 2>&1 | head -c 600; echo
sleep 12; $O service stop 2>&1 | tail -2
