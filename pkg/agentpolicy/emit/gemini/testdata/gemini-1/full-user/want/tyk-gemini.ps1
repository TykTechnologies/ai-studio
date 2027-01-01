# Starts Gemini CLI with the gateway. Written by Tyk AI Studio.
$key = & 'tyk-ai' 'token' '--agent' 'gemini-cli' '--studio' 'https://studio.example.com'
if ($LASTEXITCODE -ne 0) { exit 1 }
if (-not $key) {
  [Console]::Error.WriteLine('There is no key for the gateway. Sign in with tyk-ai login first.')
  exit 1
}
$set = @{
  'GEMINI_API_KEY' = $key
  'GEMINI_API_KEY_AUTH_MECHANISM' = 'bearer'
  'GEMINI_CLI_CUSTOM_HEADERS' = 'X-Tyk-Project: ACME, X-Tyk-Agent-Type: gemini_cli'
  'GOOGLE_GEMINI_BASE_URL' = 'https://gw.example.com/llm/call/google'
}
$before = @{}
$code = 1
foreach ($name in $set.Keys) { $before[$name] = [Environment]::GetEnvironmentVariable($name) }
try {
  foreach ($name in $set.Keys) { [Environment]::SetEnvironmentVariable($name, $set[$name]) }
  & gemini @args
  $code = $LASTEXITCODE
} finally {
  foreach ($name in $set.Keys) { [Environment]::SetEnvironmentVariable($name, $before[$name]) }
}
exit $code
