{{- define "flashpin.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "flashpin.fullname" -}}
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

{{- define "flashpin.chart" -}}
  {{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "flashpin.selectorLabels" -}}
app.kubernetes.io/name: {{ include "flashpin.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "flashpin.labels" -}}
helm.sh/chart: {{ include "flashpin.chart" . }}
{{ include "flashpin.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "flashpin.serviceAccountName" -}}
  {{- if .Values.serviceAccount.create }}
{{- default (include "flashpin.fullname" .) .Values.serviceAccount.name }}
  {{- else }}
{{- default "default" .Values.serviceAccount.name }}
  {{- end }}
{{- end }}

{{- define "flashpin.webhookServiceName" -}}
  {{- printf "%s-webhook" (include "flashpin.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "flashpin.webhookSecretName" -}}
  {{- printf "%s-webhook-tls" (include "flashpin.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "flashpin.quobyteSecretName" -}}
  {{- .Values.quobyte.existingSecret | default (printf "%s-quobyte" (include "flashpin.fullname" .) | trunc 63 | trimSuffix "-") }}
{{- end }}
