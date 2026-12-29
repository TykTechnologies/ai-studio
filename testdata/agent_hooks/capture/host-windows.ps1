# Installs the clients on a rented Windows machine and runs every case. Run as Administrator:
#   host-windows.ps1 -Base <proxy base URL> -Token <proxy token> [-Git] [-Filter <regular expression>]
# Run it first without -Git, then with it: Claude Code and Grok Build choose another shell when Git Bash is there.
param([Parameter(Mandatory)][string]$Base, [Parameter(Mandatory)][string]$Token, [switch]$Git, [string]$Filter = '.')
$ErrorActionPreference = 'Stop'; $ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = 'Tls12'
$here = $PSScriptRoot
Get-Content "$here\versions.env" | ForEach-Object { $k, $v = $_ -split '=', 2; Set-Variable $k $v }
function Get-Checked($url, $sha256, $file) {
  Invoke-WebRequest $url -OutFile $file
  if ((Get-FileHash -Algorithm SHA256 $file).Hash -ne $sha256) { throw "wrong checksum: $url" }
}
if (-not (Test-Path C:\node\node.exe)) {
  Get-Checked "https://nodejs.org/dist/$NODE/node-$NODE-win-x64.zip" $NODE_WIN_X64 "$env:TEMP\node.zip"
  Expand-Archive "$env:TEMP\node.zip" C:\node-zip; Move-Item "C:\node-zip\node-$NODE-win-x64" C:\node
}
$env:Path = "C:\node;$env:Path"
if ($Git -and -not (Test-Path 'C:\Program Files\Git\bin\bash.exe')) {
  Get-Checked $GIT_WINDOWS_URL $GIT_WINDOWS_SHA256 "$env:TEMP\git.exe"
  Start-Process -Wait "$env:TEMP\git.exe" '/VERYSILENT', '/NORESTART'
}
if ($Git) { $env:Path = "C:\Program Files\Git\cmd;$env:Path" }
# npm writes notices to stderr, which Windows PowerShell would treat as errors.
cmd /c "npm i -g @anthropic-ai/claude-code@$CLAUDE @openai/codex@$CODEX @xai-official/grok@$GROK 2>&1"
if ($LASTEXITCODE) { throw 'npm install failed' }
New-Item -ItemType Directory -Force C:\ProgramData\tyk-probe | Out-Null
New-Item -ItemType File -Force C:\ProgramData\tyk-probe\disposable | Out-Null # run.mjs refuses to run without it
$tag = if ($Git) { 'git-bash' } else { 'no-git' }
$env:PROBE_DISPOSABLE = '1'; $env:PROBE_OUT = "$here\out-$tag"; $env:PROBE_BASE = $Base; $env:PROBE_TOKEN = $Token
foreach ($c in 'claude', 'codex', 'grok') {
  Remove-Item "$here\run-$tag-$c.txt" -ErrorAction SilentlyContinue
  # Which spelling of the command works decides how the other cases are written.
  cmd /c "node `"$here\run.mjs`" $c windows-command 2>&1" | Tee-Object -Append "$here\run-$tag-$c.txt"
  $style = 'quoted', 'slash', 'plain' | Where-Object { Select-String -Quiet "windows-command-$_ .*PreToolUse" "$here\run-$tag-$c.txt" } | Select-Object -First 1
  if (-not $style) { "$c ran the hook with no spelling: skipped" | Tee-Object -Append "$here\run-$tag-$c.txt"; continue }
  $env:PROBE_STYLE = $style
  "$c uses $style" | Tee-Object -Append "$here\run-$tag-$c.txt"
  cmd /c "node `"$here\run.mjs`" $c `"^(?!windows-command)(?=.*($Filter))`" 2>&1" | Tee-Object -Append "$here\run-$tag-$c.txt"
  Remove-Item Env:PROBE_STYLE
}
# Can a user without administrator rights create or change the machine-wide files?
& { foreach ($d in 'C:\Program Files\ClaudeCode', 'C:\ProgramData\OpenAI\Codex', 'C:\ProgramData\Cursor') {
  New-Item -ItemType Directory -Force $d | Out-Null; icacls $d
} } | Out-File -Encoding utf8 "$here\writable.txt"
icacls C:\ProgramData | Out-File -Append -Encoding utf8 "$here\writable.txt"
