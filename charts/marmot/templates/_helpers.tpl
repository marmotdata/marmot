{{/*
Expand the name of the chart.
*/}}
{{- define "marmot.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "marmot.fullname" -}}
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
{{- define "marmot.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "marmot.labels" -}}
helm.sh/chart: {{ include "marmot.chart" . }}
{{ include "marmot.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "marmot.selectorLabels" -}}
app.kubernetes.io/name: {{ include "marmot.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "marmot.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "marmot.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Create the name of the embedded PostgreSQL resources.
*/}}
{{- define "marmot.postgresqlName" -}}
{{- printf "%s-postgresql" (include "marmot.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create the name of the embedded PostgreSQL headless service.
*/}}
{{- define "marmot.postgresqlHeadlessServiceName" -}}
{{- printf "%s-hl" (include "marmot.postgresqlName" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Resolve the Secret used for embedded PostgreSQL credentials.
*/}}
{{- define "marmot.postgresqlSecretName" -}}
{{- default (include "marmot.postgresqlName" .) .Values.postgresql.auth.existingSecret }}
{{- end }}

{{/*
Whether plugins running outside Marmot may connect to serve queries. Empty when off, so it works with if.
*/}}
{{- define "marmot.serveEnabled" -}}
{{- with .Values.config.query }}{{- with .serve }}{{- if .enabled }}true{{- end }}{{- end }}{{- end }}
{{- end }}

{{/*
The serve listener's port, taken from config.query.serve.listen_address.
*/}}
{{- define "marmot.servePort" -}}
{{- splitList ":" .Values.config.query.serve.listen_address | last }}
{{- end }}

{{/*
Whether the plugin cache lives on a persistent volume. "auto" turns it on for a single replica without autoscaling, where a ReadWriteOnce volume is safe; with more pods it has to be switched on explicitly with a ReadWriteMany access mode.
*/}}
{{- define "marmot.pluginsPersistence" -}}
{{- $p := (.Values.plugins | default dict).persistence | default dict }}
{{- $enabled := $p.enabled }}
{{- if or (kindIs "invalid" $enabled) (eq (toString $enabled) "auto") }}
{{- if and (not .Values.autoscaling.enabled) (eq (int .Values.replicaCount) 1) }}true{{- end }}
{{- else if $enabled }}true{{- end }}
{{- end }}

{{/*
Whether more than one Marmot pod can run at once, so a shared plugin volume must be ReadWriteMany.
*/}}
{{- define "marmot.multiReplica" -}}
{{- if or .Values.autoscaling.enabled (gt (int .Values.replicaCount) 1) }}true{{- end }}
{{- end }}

{{/*
Whether the plugin volume's access modes include ReadWriteMany.
*/}}
{{- define "marmot.pluginsVolumeShared" -}}
{{- if has "ReadWriteMany" (.Values.plugins.persistence.accessModes | default list) }}true{{- end }}
{{- end }}

{{/*
Name of the plugin cache claim.
*/}}
{{- define "marmot.pluginsClaimName" -}}
{{- if .Values.plugins.persistence.existingClaim }}
{{- .Values.plugins.persistence.existingClaim }}
{{- else }}
{{- printf "%s-plugins" (include "marmot.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
