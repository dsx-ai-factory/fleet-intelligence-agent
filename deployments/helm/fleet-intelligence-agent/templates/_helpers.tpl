{{- define "fleet-intelligence-agent.name" -}}
{{- .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "fleet-intelligence-agent.fullname" -}}
{{- include "fleet-intelligence-agent.name" . -}}
{{- end -}}

{{- define "fleet-intelligence-agent.chartLabels" -}}
app.kubernetes.io/name: {{ include "fleet-intelligence-agent.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/version: {{ .Chart.AppVersion }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{- define "fleet-intelligence-agent.labels" -}}
{{- include "fleet-intelligence-agent.metadata" (list (include "fleet-intelligence-agent.chartLabels" .) .Values.commonLabels) -}}
{{- end -}}

{{- define "fleet-intelligence-agent.gatewayLabels" -}}
{{- include "fleet-intelligence-agent.metadata" (list (include "fleet-intelligence-agent.chartLabels" .) "app.kubernetes.io/component: otel-gateway" .Values.commonLabels) -}}
{{- end -}}

{{- define "fleet-intelligence-agent.selectorLabels" -}}
app.kubernetes.io/name: {{ include "fleet-intelligence-agent.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/* An explicit boolean wins; automatic mode follows agent enrollment. */}}
{{- define "fleet-intelligence-agent.gatewayEnabled" -}}
{{- if kindIs "bool" .Values.otelGateway.enabled -}}
{{- if .Values.otelGateway.enabled }}true{{ end -}}
{{- else if .Values.enroll.enabled -}}
true
{{- end -}}
{{- end -}}

{{/* Agent enrollment accepts legacy URL paths, which it normalizes to the origin. */}}
{{- define "fleet-intelligence-agent.backendOrigin" -}}
{{- $url := urlParse (required "enroll.endpoint is required for automatic gateway configuration" .Values.enroll.endpoint) -}}
{{- if or (ne $url.scheme "https") (empty $url.host) (not (empty $url.userinfo)) (not (empty $url.query)) (not (empty $url.fragment)) -}}
{{- fail "enroll.endpoint must be an absolute HTTPS URL without credentials, query or fragment" -}}
{{- end -}}
{{- printf "%s://%s" $url.scheme $url.host -}}
{{- end -}}

{{/*
Renders labels or annotations from a list of chart-managed YAML strings and
user maps. Chart-managed keys win; later maps win over earlier ones; null drops
a key. User values are quoted, so `prometheus.io/scrape: true` stays a string.
*/}}
{{- define "fleet-intelligence-agent.metadata" -}}
{{- $lines := list -}}
{{- $user := dict -}}
{{- range . -}}
{{- if kindIs "string" . -}}
{{- with . }}{{ $lines = append $lines . }}{{ end -}}
{{- else -}}
{{- range $k, $v := . }}{{ $_ := set $user $k $v }}{{ end -}}
{{- end -}}
{{- end -}}
{{- $managed := fromYaml (join "\n" $lines) -}}
{{- range $k, $v := $user -}}
{{- if and (not (hasKey $managed $k)) (not (kindIs "invalid" $v)) -}}
{{- $lines = append $lines (printf "%s: %s" (quote $k) (quote (ternary $v (toJson $v) (kindIs "string" $v)))) -}}
{{- end -}}
{{- end -}}
{{- join "\n" $lines -}}
{{- end -}}

