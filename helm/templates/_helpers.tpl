{{/*
Expand the name of the chart.
*/}}
{{- define "midsommar.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "midsommar.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "midsommar.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "midsommar.labels" -}}
helm.sh/chart: {{ include "midsommar.chart" . }}
{{ include "midsommar.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "midsommar.selectorLabels" -}}
app.kubernetes.io/name: {{ include "midsommar.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Several Studio replicas (replicaCount > 1) need a database they can share:
an external PostgreSQL, not the bundled single-pod one and not SQLite, and
the same CSRF_KEY on every replica. Fail the render with the reason.
*/}}
{{- define "midsommar.validateReplicas" -}}
{{- if gt (int .Values.replicaCount) 1 }}
{{- if eq (toString .Values.config.databaseType) "sqlite" }}
{{- fail "replicaCount > 1 needs PostgreSQL: SQLite serves one Studio process. Set config.databaseType=postgres and an external database (database.internal=false), or replicaCount=1." }}
{{- end }}
{{- if .Values.database.internal }}
{{- fail "replicaCount > 1 needs an external PostgreSQL (database.internal=false with database.url, database.host or database.existingSecret): the bundled PostgreSQL is a single pod, so it would be the one thing every replica fails with." }}
{{- end }}
{{- if not .Values.config.csrfKey }}
{{- fail "replicaCount > 1 needs config.csrfKey: every replica must share one CSRF_KEY, or a form loaded from one replica is refused by another. Generate one with: openssl rand -hex 32" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
The Deployment strategy: midsommar.strategy when set; otherwise Recreate for
one replica (two Studios never run side by side during an upgrade) and a
rolling update that keeps every replica serving for several.
*/}}
{{- define "midsommar.strategy" -}}
{{- $s := .Values.midsommar.strategy }}
{{- if not $s }}
{{- if gt (int .Values.replicaCount) 1 }}
{{- $s = dict "type" "RollingUpdate" "rollingUpdate" (dict "maxUnavailable" 0 "maxSurge" 1) }}
{{- else }}
{{- $s = dict "type" "Recreate" }}
{{- end }}
{{- end }}
strategy:
  {{- toYaml $s | nindent 2 }}
{{- end }}

{{/*
terminationGracePeriodSeconds for Studio: shutdown.terminationGracePeriodSeconds
when set, otherwise the preStop delay plus Studio's shutdown (30 s) plus a
5 s margin. A value too short to cover the delay and the shutdown fails the
render: Kubernetes would kill Studio mid-drain.
*/}}
{{- define "midsommar.terminationGracePeriod" -}}
{{- $delay := int .Values.shutdown.preStopDelaySeconds -}}
{{- $need := add $delay 30 -}}
{{- $grace := int (default 0 .Values.shutdown.terminationGracePeriodSeconds) -}}
{{- if eq $grace 0 -}}
{{- $grace = add $need 5 -}}
{{- else if lt $grace $need -}}
{{- fail (printf "shutdown.terminationGracePeriodSeconds (%d) must be at least shutdown.preStopDelaySeconds (%d) plus Studio's 30-second shutdown: %d" $grace $delay $need) -}}
{{- end -}}
{{- $grace -}}
{{- end }}

{{/*
The preStop sleep in seconds, or 0: shutdown.preStopDelaySeconds on a
cluster whose API server is 1.30 or later. The sleep action needs no shell
(the release images are distroless), but older API servers reject it, so
on them no hook is rendered (NOTES.txt says what that costs).
*/}}
{{- define "midsommar.preStopDelay" -}}
{{- if semverCompare ">=1.30-0" .Capabilities.KubeVersion.Version -}}
{{- int .Values.shutdown.preStopDelaySeconds -}}
{{- else -}}
0
{{- end -}}
{{- end }}

{{/*
"true" when the Studio pod gets the chart's /tmp: Kubernetes refuses two mounts
at one path, so a mount there in extraVolumeMounts replaces it. An upgrade with
--reuse-values has no tmp in its values, and gets it too.
*/}}
{{- define "midsommar.tmp" -}}
{{- $own := false -}}
{{- range .Values.extraVolumeMounts -}}
{{- if eq (clean .mountPath) "/tmp" -}}
{{- $own = true -}}
{{- end -}}
{{- end -}}
{{- if and (ne (toString (.Values.tmp | default dict).enabled) "false") (not $own) -}}
true
{{- end -}}
{{- end }}

{{/*
The bundled edge (microgateway subchart) must reach this release's Studio
and authenticate to it. Checked at render time:
- With no control endpoint set, the subchart's default
  (microgateway.defaultControlEndpoint) must be this release's Studio
  Service on its gRPC port; otherwise (a name override, another port) the
  render fails with the value to set.
- The gRPC Service must target the port Studio listens on (config.grpcPort).
- When the edge uses this release's Studio by default (no controlEndpoint
  or controlEndpoints): it must use TLS when Studio serves it, and its
  encryption key must be Studio's when both are in values. The auth token
  is not compared: during a token rotation the edges move to
  GRPC_AUTH_TOKEN_NEXT first, so the two differ by design.
*/}}
{{- define "midsommar.validateEdge" -}}
{{- $mgw := .Values.microgateway | default dict -}}
{{- if $mgw.enabled -}}
{{- $cfg := $mgw.config | default dict -}}
{{- range .Values.midsommar.service.ports -}}
{{- if and (eq .name "grpc") (ne (toString .targetPort) (toString $.Values.config.grpcPort)) -}}
{{- fail (printf "the grpc Service port targets %v, but AI Studio listens for gRPC on config.grpcPort %v: make them the same" .targetPort $.Values.config.grpcPort) -}}
{{- end -}}
{{- end -}}
{{- /* The rest only when the edge uses this release's Studio by default: an
       edge pointed at another control plane is that one's business. */}}
{{- if and (not $cfg.controlEndpoint) (not $cfg.controlEndpoints) -}}
{{- $port := 50051 -}}
{{- range .Values.midsommar.service.ports -}}
{{- if eq .name "grpc" -}}{{- $port = int .port -}}{{- end -}}
{{- end -}}
{{- $want := printf "%s:%d" (include "midsommar.fullname" .) $port -}}
{{- $studio := printf "%s-midsommar" .Release.Name -}}
{{- if contains "midsommar" .Release.Name -}}{{- $studio = .Release.Name -}}{{- end -}}
{{- $default := printf "%s:50051" ($studio | trunc 63 | trimSuffix "-") -}}
{{- if ne $want $default -}}
{{- fail (printf "the bundled edge would connect to %s, but this release's AI Studio gRPC Service is %s: set microgateway.config.controlEndpoint=%s" $default $want $want) -}}
{{- end -}}
{{- if and (eq (toString .Values.config.grpcTlsInsecure) "false") (ne (toString $cfg.tlsEnabled) "true") -}}
{{- fail "config.grpcTlsInsecure is false (AI Studio serves gRPC over TLS), but microgateway.config.tlsEnabled is not true: the bundled edge would connect without TLS" -}}
{{- end -}}
{{- $sec := $mgw.secrets | default dict -}}
{{- if and (not $sec.existingSecret) $sec.encryptionKey .Values.config.microgatewayEncryptionKey (ne $sec.encryptionKey .Values.config.microgatewayEncryptionKey) -}}
{{- fail "microgateway.secrets.encryptionKey must equal config.microgatewayEncryptionKey: the bundled edge decrypts what AI Studio sends with it" -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
"true" when AI Studio serves edge gRPC over TLS (config.grpcTlsInsecure is
not "true"); empty otherwise.
*/}}
{{- define "midsommar.grpcTls" -}}
{{- if ne (toString .Values.config.grpcTlsInsecure) "true" -}}true{{- end -}}
{{- end }}

{{/*
The Secret holding the gRPC server certificate: config.grpcTls.existingSecret
or the one the chart generates.
*/}}
{{- define "midsommar.grpcTlsSecretName" -}}
{{- $tls := .Values.config.grpcTls | default dict -}}
{{- $tls.existingSecret | default (printf "%s-grpc-tls" (include "midsommar.fullname" .)) -}}
{{- end }}

{{/*
gRPC TLS checks: plaintext needs an explicit allowInsecureGrpc, and the
bundled edge's TLS setting must match AI Studio's.
*/}}
{{- define "midsommar.validateGrpcTls" -}}
{{- if and (not (include "midsommar.grpcTls" .)) (ne (toString .Values.config.allowInsecureGrpc) "true") -}}
{{- fail "config.grpcTlsInsecure is true, which sends edge tokens and configuration (LLM keys included) to edges in plaintext. Keep TLS on (the chart creates a certificate), or set config.allowInsecureGrpc=true for local development only." -}}
{{- end -}}
{{- $mgw := .Values.microgateway | default dict -}}
{{- $cfg := $mgw.config | default dict -}}
{{- if and $mgw.enabled (not $cfg.controlEndpoint) (not $cfg.controlEndpoints) -}}
{{- if and (not (include "midsommar.grpcTls" .)) (eq (toString $cfg.tlsEnabled) "true") -}}
{{- fail "config.grpcTlsInsecure is true (AI Studio serves gRPC without TLS), but microgateway.config.tlsEnabled is true: set microgateway.config.tlsEnabled=false and microgateway.config.allowInsecure=true too" -}}
{{- end -}}
{{- $tls := .Values.config.grpcTls | default dict -}}
{{- if and (include "midsommar.grpcTls" .) $tls.existingSecret (not $cfg.tlsCaSecret) -}}
{{- fail "config.grpcTls.existingSecret is set: set microgateway.config.tlsCaSecret to the Secret holding the CA (ca.crt) that signed it, so the bundled edge can verify AI Studio" -}}
{{- end -}}
{{- end -}}
{{- /* An explicit endpoint naming this release's gRPC Service (needed with a
       name override, see validateEdge) still reaches the generated
       certificate, which no system trust store knows: the edge needs its CA. */}}
{{- $tls := .Values.config.grpcTls | default dict -}}
{{- if and $mgw.enabled (or $cfg.controlEndpoint $cfg.controlEndpoints) (include "midsommar.grpcTls" .) (not $tls.existingSecret) (eq (toString $cfg.tlsEnabled) "true") (not $cfg.tlsCaSecret) -}}
{{- $svc := include "midsommar.fullname" . -}}
{{- $ns := .Release.Namespace -}}
{{- $names := list $svc (printf "%s.%s" $svc $ns) (printf "%s.%s.svc" $svc $ns) (printf "%s.%s.svc.cluster.local" $svc $ns) -}}
{{- $endpoints := $cfg.controlEndpoints | default (list $cfg.controlEndpoint) -}}
{{- range $endpoints -}}
{{- $host := (splitList ":" (toString .)) | first -}}
{{- if has $host $names -}}
{{- fail (printf "microgateway.config.controlEndpoint(s) %s is this release's AI Studio, whose gRPC certificate is signed by the chart's generated CA: set microgateway.config.tlsCaSecret=%s so the bundled edge trusts it" (toString .) (include "midsommar.grpcTlsSecretName" $)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}
