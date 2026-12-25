{{- define "bgpx.fullname" -}}
{{- if contains .Chart.Name .Release.Name }}{{ .Release.Name | trunc 40 | trimSuffix "-" }}{{ else }}{{ printf "%s-%s" .Release.Name .Chart.Name | trunc 40 | trimSuffix "-" }}{{ end }}
{{- end }}

{{/* What selects a component. Call it with (list $ "web"). */}}
{{- define "bgpx.selector" -}}
app.kubernetes.io/instance: {{ (index . 0).Release.Name }}
app.kubernetes.io/component: {{ index . 1 }}
{{- end }}

{{- define "bgpx.labels" -}}
{{- $ := index . 0 -}}
{{ include "bgpx.selector" . }}
app.kubernetes.io/name: {{ $.Chart.Name }}
app.kubernetes.io/version: {{ $.Values.image.tag | default $.Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ $.Release.Service }}
helm.sh/chart: {{ printf "%s-%s" $.Chart.Name $.Chart.Version | replace "+" "_" }}
{{- end }}

{{- define "bgpx.secret" -}}
{{- if .Values.secrets.existingSecret }}{{ .Values.secrets.existingSecret }}
{{- else if .Values.secrets.values }}{{ include "bgpx.fullname" . }}
{{- else }}{{ fail "Set secrets.existingSecret, or secrets.values. See values.yaml." }}{{ end }}
{{- end }}

{{- /* "yes" if anything uses certificates. Collectors that join with a key need none. */}}
{{- define "bgpx.certificates" -}}
{{- if or .Values.collectors .Values.certManager.enabled .Values.ingest.tlsSecret }}yes{{ end }}
{{- end }}

{{- define "bgpx.ingestTLS" -}}
{{ .Values.ingest.tlsSecret | default (printf "%s-ingest-tls" (include "bgpx.fullname" .)) }}
{{- end }}

{{- define "bgpx.containerSecurity" -}}
{ allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: { drop: [ALL] } }
{{- end }}

{{- define "bgpx.pullSecrets" -}}
{{- with .Values.image.pullSecrets }}
imagePullSecrets: {{ toJson . }}
{{- end }}
{{- end }}

{{- define "bgpx.metricsRule" }}
    - ports: [{ port: metrics }]
      {{- with .Values.networkPolicy.metricsFrom }}
      from: {{- toYaml . | nindent 8 }}
      {{- end }}
{{- end }}
