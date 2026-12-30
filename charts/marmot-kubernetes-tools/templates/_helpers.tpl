{{- define "marmot-tools.fullname" -}}
{{- if contains .Chart.Name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "marmot-tools.labels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{- define "marmot-tools.serviceAccountName" -}}
{{- default (include "marmot-tools.fullname" .) .Values.serviceAccount.name -}}
{{- end -}}

{{/* The username the API server gives requests made with the ServiceAccount's token. */}}
{{- define "marmot-tools.username" -}}
{{- printf "system:serviceaccount:%s:%s" .Release.Namespace (include "marmot-tools.serviceAccountName" .) -}}
{{- end -}}

{{/* Whether any namespaced verb, the reads, the triggers or discovery are on, so a Role has something to grant. */}}
{{- define "marmot-tools.namespaced" -}}
{{- with .Values.tools -}}
{{- if or .scale .rolloutRestart .setImage .breakGlass .cronJobs .observe -}}true{{- end -}}
{{- end -}}
{{- if or .Values.triggers.enabled .Values.discovery.enabled -}}true{{- end -}}
{{- end -}}


{{/* What triggers watch, namespaced or cluster wide. */}}
{{- define "marmot-tools.triggerRules" -}}
- apiGroups: [""]
  resources: ["pods", "events", "persistentvolumeclaims"]
  verbs: ["get", "list", "watch"]
- apiGroups: ["apps"]
  resources: ["replicasets", "deployments", "statefulsets", "daemonsets"]
  verbs: ["get", "list", "watch"]
- apiGroups: ["batch"]
  resources: ["jobs", "cronjobs"]
  verbs: ["get", "list", "watch"]
- apiGroups: ["autoscaling"]
  resources: ["horizontalpodautoscalers"]
  verbs: ["get", "list", "watch"]
{{- end -}}


{{/* The policy's name. It is cluster-scoped, so it carries the namespace and two releases of one name never share it. */}}
{{- define "marmot-tools.policyName" -}}
{{- printf "%s.%s" .Release.Namespace (include "marmot-tools.fullname" .) -}}
{{- end -}}

{{/*
What the switched on tools write on each resource, as a tree of keys: true
may hold anything, a map is compared key by key again, and images is a list
of containers of which only the image may differ. Everything else must stay
as it was.
*/}}
{{- define "marmot-tools.writes" -}}
{{- $t := .Values.tools -}}
{{- $template := dict -}}
{{- if $t.rolloutRestart -}}
{{- $_ := set $template "metadata" (dict "annotations" (dict "kubectl.kubernetes.io/restartedAt" true)) -}}
{{- end -}}
{{- if or $t.setImage $t.breakGlass -}}
{{- $_ := set $template "spec" (dict "containers" "images" "initContainers" "images") -}}
{{- end -}}
{{- $workload := dict -}}
{{- if $template -}}{{- $_ := set $workload "template" $template -}}{{- end -}}
{{- $scaled := deepCopy $workload -}}
{{- if or $t.scale $t.breakGlass -}}{{- $_ := set $scaled "replicas" true -}}{{- end -}}
{{- $cronJob := dict -}}
{{- if $t.cronJobs -}}{{- $_ := set $cronJob "suspend" true -}}{{- end -}}
{{- $node := dict -}}
{{- if $t.cordon -}}{{- $_ := set $node "unschedulable" true -}}{{- end -}}
{{- dict "deployments" $scaled "statefulsets" $scaled "daemonsets" $workload "cronjobs" $cronJob "nodes" $node | toYaml -}}
{{- end -}}

{{/*
A CEL expression that is true when a and b, both dyn maps, hold the same but
for what tree names. As dyn, an object is walked key by key, so a field this
chart has never heard of is compared too. [x].all(v, ...) names a value.
*/}}
{{- define "marmot-tools.same" -}}
{{- $a := .a -}}{{- $b := .b -}}{{- $d := int .depth -}}
{{- $k := printf "k%d" $d -}}{{- $x := printf "a%d" $d -}}{{- $y := printf "b%d" $d -}}
{{- $names := keys .tree | sortAlpha -}}
{{- if hasKey .tree "*" -}}
({{ $a }}.map(k, k) + {{ $b }}.map(k, k)).all({{ $k }},
  [{{ $k }} in {{ $a }} ? {{ $a }}[{{ $k }}] : {}].all({{ $x }}, [{{ $k }} in {{ $b }} ? {{ $b }}[{{ $k }}] : {}].all({{ $y }},
{{ include "marmot-tools.same" (dict "a" $x "b" $y "tree" (get .tree "*") "depth" (add1 $d)) | indent 2 }})))
{{- else -}}
{{ $a }}.all({{ $k }}, {{ if $names }}{{ $k }} in {{ $names | toJson }} || {{ end }}({{ $k }} in {{ $b }} && {{ $a }}[{{ $k }}] == {{ $b }}[{{ $k }}])) &&
{{ $b }}.all({{ $k }}, {{ if $names }}{{ $k }} in {{ $names | toJson }} || {{ end }}{{ $k }} in {{ $a }})
{{- range $name := $names }}
{{- $sub := get $.tree $name }}
{{- $q := $name | toJson }}
{{- if kindIs "map" $sub }} &&
[{{ $q }} in {{ $a }} ? {{ $a }}[{{ $q }}] : {}].all({{ $x }}, [{{ $q }} in {{ $b }} ? {{ $b }}[{{ $q }}] : {}].all({{ $y }},
{{ include "marmot-tools.same" (dict "a" $x "b" $y "tree" $sub "depth" (add1 $d)) | indent 2 }}))
{{- else if eq (toString $sub) "images" }} &&
[{{ $q }} in {{ $a }} ? {{ $a }}[{{ $q }}] : []].all({{ $x }}, [{{ $q }} in {{ $b }} ? {{ $b }}[{{ $q }}] : []].all({{ $y }},
  {{ $x }}.map(c, c.name) == {{ $y }}.map(c, c.name) &&
  {{ $x }}.all(c, {{ $y }}.exists(o, o.name == c.name &&
    c.all(k, k == "image" || (k in o && o[k] == c[k])) && o.all(k, k in c)))))
{{- end }}
{{- end }}
{{- end -}}
{{- end -}}

{{/* The same tree in the form of a managedFields entry, where a key x is f:x, a container is one key and "." is the map itself. */}}
{{- define "marmot-tools.fields" -}}
{{- $out := dict "." true -}}
{{- range $name, $sub := .tree -}}
{{- if kindIs "map" $sub -}}
{{- $_ := set $out (printf "f:%s" $name) (include "marmot-tools.fields" (dict "tree" $sub) | fromYaml) -}}
{{- else if eq (toString $sub) "images" -}}
{{- $_ := set $out (printf "f:%s" $name) (dict "*" (dict "." true "f:image" true)) -}}
{{- else -}}
{{- $_ := set $out (printf "f:%s" $name) true -}}
{{- end -}}
{{- end -}}
{{- $out | toYaml -}}
{{- end -}}
