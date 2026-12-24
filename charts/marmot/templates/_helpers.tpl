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
helm.sh/chart: {{ include "marmot.chart" . | quote }}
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
app.kubernetes.io/name: {{ include "marmot.name" . | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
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
Whether the ServiceAccount in the cluster is one that charts 1.5.0 to 1.8.0 created as a Helm hook for this release. Helm does not count a hook as part of the release, so it refuses both to create the account again and to take it over. It is left as it is: replacing it would end the access of the pods that run as it.
*/}}
{{- define "marmot.serviceAccountFromHook" -}}
{{- with lookup "v1" "ServiceAccount" .Release.Namespace (include "marmot.serviceAccountName" .) }}
{{- $labels := .metadata.labels | default dict }}
{{- $annotations := .metadata.annotations | default dict }}
{{- if and (hasKey $annotations "helm.sh/hook") (eq (get $labels "app.kubernetes.io/instance") $.Release.Name) (not (hasKey $annotations "meta.helm.sh/release-name")) }}true{{- end }}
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
Whether the plugin cache lives on a persistent volume. It is off unless plugins.persistence.enabled is true, so an upgrade never creates a claim on its own.
*/}}
{{- define "marmot.pluginsPersistence" -}}
{{- if ((.Values.plugins | default dict).persistence | default dict).enabled }}true{{- end }}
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

{{/*
Whether Marmot may start its local runner, which runs plugin tools. On unless config.plugins.local_runner.enabled is false, as in the server.
*/}}
{{- define "marmot.localRunnerEnabled" -}}
{{- $runner := (.Values.config.plugins | default dict).local_runner | default dict }}
{{- if ne (toString (get $runner "enabled")) "false" }}true{{- end }}
{{- end }}

{{/*
Whether pods need an address the others can reach: to pass on queries for plugins connected to them, or tools to the one pod that runs the local runner.
*/}}
{{- define "marmot.replicaAddress" -}}
{{- if or (include "marmot.serveEnabled" .) (and (include "marmot.multiReplica" .) (include "marmot.localRunnerEnabled" .)) }}true{{- end }}
{{- end }}

{{/*
The Role rules each tool of the Kubernetes plugin needs, from the API calls it makes in plugins/kubernetes. A plan is a dry run of the same patch, so it needs patch too. cordon and uncordon are left out because nodes are cluster scoped, and Marmot's own ServiceAccount never gets cluster-wide write access.
*/}}
{{- define "marmot.kubernetesToolRules" -}}
scale:
  - apiGroups: ["apps"]
    resources: ["deployments", "statefulsets"]
    verbs: ["get", "patch"]
  - apiGroups: ["autoscaling"]
    resources: ["horizontalpodautoscalers"]
    verbs: ["list"]
rollout_restart:
  - apiGroups: ["apps"]
    resources: ["deployments", "statefulsets", "daemonsets"]
    verbs: ["get", "patch"]
rollout_undo:
  - apiGroups: ["apps"]
    resources: ["deployments"]
    verbs: ["get", "patch"]
  - apiGroups: ["apps"]
    resources: ["replicasets"]
    verbs: ["list"]
{{- range list "suspend_cronjob" "resume_cronjob" }}
{{ . }}:
  - apiGroups: ["batch"]
    resources: ["cronjobs"]
    verbs: ["get", "patch"]
{{- end }}
workload_status:
  - apiGroups: ["apps"]
    resources: ["deployments", "statefulsets", "daemonsets"]
    verbs: ["get"]
  - apiGroups: [""]
    resources: ["pods"]
    verbs: ["list"]
pod_logs:
  - apiGroups: [""]
    resources: ["pods", "pods/log"]
    verbs: ["get"]
recent_events:
  - apiGroups: [""]
    resources: ["events"]
    verbs: ["list"]
  # the object the events are about, read only when the pipeline sets tools.selector
  - apiGroups: [""]
    resources: ["pods"]
    verbs: ["get"]
  - apiGroups: ["apps"]
    resources: ["deployments", "statefulsets", "daemonsets"]
    verbs: ["get"]
  - apiGroups: ["batch"]
    resources: ["jobs", "cronjobs"]
    verbs: ["get"]
{{- range $tool, $verbs := dict "reconcile" (list "get" "patch") "suspend" (list "get" "patch") "resume" (list "get" "patch") "flux_status" (list "get") "flux_list" (list "list") }}
{{ $tool }}:
  - apiGroups: ["source.toolkit.fluxcd.io"]
    resources: ["gitrepositories", "ocirepositories", "helmrepositories", "helmcharts", "buckets"]
    verbs: {{ toJson $verbs }}
  - apiGroups: ["kustomize.toolkit.fluxcd.io"]
    resources: ["kustomizations"]
    verbs: {{ toJson $verbs }}
  - apiGroups: ["helm.toolkit.fluxcd.io"]
    resources: ["helmreleases"]
    verbs: {{ toJson $verbs }}
  {{- if eq $tool "flux_status" }}
  - apiGroups: [""]
    resources: ["events"]
    verbs: ["list"]
  {{- end }}
{{- end }}
{{- end }}

{{/*
The command that prints the link for the first password, as people run it
*/}}
{{- define "marmot.setupLinkCommand" -}}
kubectl exec -n {{ .Release.Namespace }} deploy/{{ include "marmot.fullname" . }} -- marmot setup-link --config /etc/marmot/config.yaml
{{- end }}
