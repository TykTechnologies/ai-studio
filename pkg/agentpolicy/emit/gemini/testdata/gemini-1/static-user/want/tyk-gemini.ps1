# Starts Gemini CLI with the gateway. Written by Tyk AI Studio.
$key = $env:TYK_API_KEY
if (-not $key) {
  [Console]::Error.WriteLine('Set the environment variable TYK_API_KEY to your key for the gateway.')
  exit 1
}
$set = @{
  'GEMINI_API_KEY' = $key
  'GEMINI_API_KEY_AUTH_MECHANISM' = 'bearer'
  'GOOGLE_GEMINI_BASE_URL' = 'https://gw.example.com/llm/call/google'
  'OTEL_NODE_RESOURCE_DETECTORS' = 'env,host,os'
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
