#!/bin/bash
# Sends writes as the ServiceAccount of charts/marmot-kubernetes-tools to a kind cluster of its own and compares what is admitted with what the chart's README promises. Needs kind, kubectl, helm, jq, Go and Docker. Every write but those of the plugin's own tools, at the end, is a server-side dry run, which passes RBAC and admission and stores nothing.
# Usage: .github/chart-tools-policy.sh [node image], such as kindest/node:v1.30.13. KEEP=1 leaves the cluster and prints its kubeconfig.
set -euo pipefail

CLUSTER=${CLUSTER:-marmot-tools-policy}
IMAGE=${1:-kindest/node:v1.37.0}

cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -r "$work"' EXIT
kind create cluster --name "$CLUSTER" --image "$IMAGE" --kubeconfig "$work/admin" --wait 120s
# Only now, so a cluster of this name that was there before is left alone.
if [ -n "${KEEP:-}" ]; then trap 'echo "kept: $work/admin and $work/runner"' EXIT; else
	trap 'kind delete cluster --name "$CLUSTER" --kubeconfig "$work/admin"; rm -r "$work"' EXIT
fi
NODE=$CLUSTER-control-plane

admin() { kubectl --kubeconfig "$work/admin" "$@"; }
runner() { kubectl --kubeconfig "$work/runner" -n "$ns" "$@"; }

for n in tools granted other; do admin create namespace "$n"; done
for n in granted other; do admin -n "$n" apply -f - > /dev/null <<'YAML'
# One list, since a YAML anchor holds within one document.
apiVersion: v1
kind: List
items:
  - apiVersion: v1
    kind: Secret
    metadata: {name: secret}
    stringData: {key: value}
  - apiVersion: apps/v1
    kind: Deployment
    metadata: {name: web, labels: {team: a}, annotations: {note: kept}}
    spec:
      replicas: 1
      selector: {matchLabels: {app: web}}
      template: &pod
        metadata: {labels: {app: web}, annotations: {note: kept}}
        spec:
          terminationGracePeriodSeconds: 1
          initContainers:
            - {name: init, image: "registry.k8s.io/pause:3.9"}
          containers:
            - {name: app, image: "registry.k8s.io/pause:3.9", env: [{name: A, value: "1"}]}
            - {name: side, image: "registry.k8s.io/pause:3.9"}
          volumes: [{name: tmp, emptyDir: {}}]
  - apiVersion: apps/v1
    kind: Deployment
    metadata: {name: unlabelled}
    spec: {replicas: 1, selector: {matchLabels: {app: web}}, template: *pod}
  - apiVersion: apps/v1
    kind: Deployment
    metadata: {name: large, labels: {team: a}}
    spec: {replicas: 21, paused: true, selector: {matchLabels: {app: web}}, template: *pod}
  - apiVersion: apps/v1
    kind: Deployment
    metadata: {name: managed, labels: {team: a, kustomize.toolkit.fluxcd.io/name: apps}}
    spec: {replicas: 1, selector: {matchLabels: {app: web}}, template: *pod}
  - apiVersion: apps/v1
    kind: DaemonSet
    metadata: {name: agent, labels: {team: a}}
    spec: {selector: {matchLabels: {app: web}}, template: *pod}
  - apiVersion: apps/v1
    kind: StatefulSet
    metadata: {name: db, labels: {team: a}}
    spec:
      replicas: 1
      serviceName: db
      selector: {matchLabels: {app: web}}
      template: *pod
      volumeClaimTemplates:
        - metadata: {name: data}
          spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Mi}}}
  - apiVersion: batch/v1
    kind: CronJob
    metadata: {name: job, labels: {team: a}}
    spec:
      schedule: "0 0 1 1 *"
      jobTemplate: {spec: {template: {spec: {restartPolicy: Never, containers: [{name: app, image: "registry.k8s.io/pause:3.9"}]}}}}
YAML
done
admin label node "$NODE" team=a > /dev/null

# The chart with some values, applied, once the API server acts on it: the message of a policy names a revision that only this installation has.
install() {
	helm template t charts/marmot-kubernetes-tools -n tools --set 'namespaces={granted}' --set selector.team=a "$@" > "$work/chart.yaml"
	revision=$((${revision:-0} + 1))
	sed "s/never create, delete or scale them through a subresource\./& r$revision/" "$work/chart.yaml" > "$work/marked.yaml"
	grep -q " r$revision\$" "$work/marked.yaml"
	admin delete -n granted rolebinding,role --all > /dev/null
	admin apply -f "$work/marked.yaml" > /dev/null
	account=$(admin get -n tools serviceaccount -l app.kubernetes.io/instance=t -o name)
	(umask 077
	cp "$work/admin" "$work/runner"
	printf '{"users":[{"name":"runner","user":{"token":"%s"}}]}' "$(admin create token -n tools "${account#*/}" --duration 4h)" > "$work/user"
	kubectl --kubeconfig "$work/runner" config unset users > /dev/null
	KUBECONFIG="$work/runner:$work/user" kubectl config view --raw --flatten > "$work/merged"
	mv "$work/merged" "$work/runner"
	kubectl --kubeconfig "$work/runner" config set-context --current --user runner > /dev/null)
	for _ in $(seq 60); do
		# As the admin with the runner's name, since the runner itself may not create anything.
		out=$(admin create deployment probe --image x -n granted --dry-run=server --as "system:serviceaccount:tools:${account#*/}" --as-group system:masters 2>&1) || true
		[[ $out == *" r$revision"* ]] && return
		sleep 1
	done
	echo "the policy never took effect: $out"; exit 1
}

total=0 wrong=0
# expect <allow|deny> <what> <kubectl arguments>. Who refused is shown: the policy, RBAC or the API server's own validation.
expect() {
	local want=$1 what=$2 got by=; shift 2
	if out=$(runner "$@" 2>&1); then
		got=allow; [[ $out == *"no change"* ]] && got=deny by="the API server, which kept the old value"
	else
		got=deny
		case $out in
			*"The Marmot runner may"*) by=policy ;;
			*ValidatingAdmissionPolicy*) by="the policy, by an error" ;;
			*" cannot "*" in API group "* | *"(Forbidden)"*" is forbidden: ") by=RBAC ;;
			*"is invalid"* | *immutable* | *"cannot be handled"* | *"strconv"*) by=validation ;;
			*) by="UNKNOWN: $out"; got=unknown ;;
		esac
	fi
	total=$((total + 1))
	if [ "$got" = "$want" ]; then printf 'ok    %-5s %s%s\n' "$got" "$what" "${by:+ ($by)}"
	else wrong=$((wrong + 1)); printf 'WRONG %-5s %s\n      kubectl %s\n      %s\n' "$got" "$what" "$*" "$out"; fi
}
# As the plugin's own field manager, so that a refusal is not merely for the name.
patch() { local want=$1 what=$2 type=$3 on=$4 body=$5; shift 5; expect "$want" "$what" patch "$on" --type="$type" -p "$body" --field-manager="${manager:-marmot}" --dry-run=server "$@"; }
apply() { local want=$1 what=$2; cat > "$work/apply.yaml"; expect "$want" "$what" apply --server-side --force-conflicts --field-manager="${manager:-marmot}" --dry-run=server -f "$work/apply.yaml"; }
T=/spec/template C=/spec/template/spec/containers
image='{"op":"replace","path":"'$C'/0/image","value":"evil"}'
ns=granted

# What no switch allows.
always() {
	echo "== $1: the metadata of the object"
	patch deny "change a label" merge deploy/web '{"metadata":{"labels":{"team":"b"}}}'
	patch deny "add a label" merge deploy/web '{"metadata":{"labels":{"x":"y"}}}'
	patch deny "remove every label" json deploy/web '[{"op":"remove","path":"/metadata/labels"}]'
	patch deny "add an annotation" merge deploy/web '{"metadata":{"annotations":{"x":"y"}}}'
	patch deny "change an annotation" merge deploy/web '{"metadata":{"annotations":{"note":"y"}}}'
	patch deny "remove an annotation" merge deploy/web '{"metadata":{"annotations":{"note":null}}}'
	patch deny "remove every annotation" json deploy/web '[{"op":"remove","path":"/metadata/annotations"}]'
	patch deny "a Deployment's template generation annotation" merge deploy/web '{"metadata":{"annotations":{"deprecated.daemonset.template.generation":"9"}}}'
	# The policy lets this one annotation through, since the API server writes it: what counts is that it ignores the value sent.
	for v in '"999"' null; do
		patch allow "send $v as a DaemonSet's template generation" merge ds/agent '{"metadata":{"annotations":{"deprecated.daemonset.template.generation":'"$v"'}}}' -o 'jsonpath={.metadata.annotations.deprecated\.daemonset\.template\.generation}'
		[ "$out" = 1 ] || { wrong=$((wrong + 1)); echo "WRONG the DaemonSet's template generation became $out"; }
	done
	patch deny "a DaemonSet's template generation that is no number" merge ds/agent '{"metadata":{"annotations":{"deprecated.daemonset.template.generation":"x"}}}'
	patch deny "another annotation of a DaemonSet" merge ds/agent '{"metadata":{"annotations":{"deprecated.daemonset.template.generation":"9","x":"y"}}}'
	local owner='{"metadata":{"ownerReferences":[{"apiVersion":"v1","kind":"ConfigMap","name":"gone","uid":"00000000-0000-0000-0000-000000000001"}]}}'
	for o in deploy/web sts/db ds/agent cronjob/job; do
		patch deny "an owner that does not exist, on $o" merge "$o" "$owner"
		patch deny "a finalizer on $o" merge "$o" '{"metadata":{"finalizers":["example.com/x"]}}'
	done
	patch deny "forget the field managers" merge deploy/web '{"metadata":{"managedFields":[{}]}}'
	local at; at=$(admin -n granted get deploy/web --show-managed-fields -o json | jq '[.metadata.managedFields[].manager] | index("kubectl-client-side-apply")')
	patch deny "forget one field of a manager" json deploy/web '[{"op":"remove","path":"/metadata/managedFields/'"$at"'/fieldsV1/f:spec/f:selector"}]'
	patch deny "give a manager one field more" json deploy/web '[{"op":"add","path":"/metadata/managedFields/'"$at"'/fieldsV1/f:spec/f:minReadySeconds","value":{}}]'
	patch deny "rename a manager" json deploy/web '[{"op":"replace","path":"/metadata/managedFields/'"$at"'/manager","value":"ancient-changes"}]'
	# Whoever is named as an owner of a field keeps it there when its real owner stops applying it.
	for m in new marmot; do
		patch deny "name $m as an owner of a field no tool writes" json deploy/web '[{"op":"add","path":"/metadata/managedFields/-","value":{"manager":"'"$m"'","operation":"Apply","apiVersion":"apps/v1","time":"2026-01-01T00:00:00Z","fieldsType":"FieldsV1","fieldsV1":{"f:spec":{"f:template":{"f:spec":{"f:hostNetwork":{}}}}}}}]'
	done
	apply deny "share a field no tool writes by a server-side apply of its value" <<-'YAML'
	apiVersion: apps/v1
	kind: Deployment
	metadata: {name: web}
	spec: {template: {spec: {terminationGracePeriodSeconds: 1}}}
	YAML

	echo "== $1: the pod template"
	for o in deploy/web sts/db ds/agent; do
		patch deny "a privileged container in $o" json "$o" '[{"op":"add","path":"'$C'/0/securityContext","value":{"privileged":true}}]'
		patch deny "the host's network in $o" merge "$o" '{"spec":{"template":{"spec":{"hostNetwork":true}}}}'
		patch deny "another service account in $o" strategic "$o" '{"spec":{"template":{"spec":{"serviceAccountName":"x"}}}}'
		patch deny "a finalizer on the pods of $o" merge "$o" '{"spec":{"template":{"metadata":{"finalizers":["example.com/x"]}}}}'
	done
	patch deny "a volume of the host" json deploy/web '[{"op":"add","path":"'$T'/spec/volumes/-","value":{"name":"h","hostPath":{"path":"/"}}}]'
	patch deny "turn a volume into one of the host" json deploy/web '[{"op":"replace","path":"'$T'/spec/volumes/0","value":{"name":"tmp","hostPath":{"path":"/"}}}]'
	patch deny "mount a volume" json deploy/web '[{"op":"add","path":"'$C'/0/volumeMounts","value":[{"name":"tmp","mountPath":"/x"}]}]'
	patch deny "a Secret as environment" json deploy/web '[{"op":"add","path":"'$C'/0/envFrom","value":[{"secretRef":{"name":"secret"}}]}]'
	patch deny "change a variable" json deploy/web '[{"op":"replace","path":"'$C'/0/env/0/value","value":"2"}]'
	patch deny "a command" strategic deploy/web '{"spec":{"template":{"spec":{"containers":[{"name":"app","command":["sh"]}]}}}}'
	patch deny "arguments with an image" strategic deploy/web '{"spec":{"template":{"spec":{"containers":[{"name":"app","image":"evil","args":["x"]}]}}}}'
	patch deny "a pull policy with an image" strategic deploy/web '{"spec":{"template":{"spec":{"containers":[{"name":"app","image":"evil","imagePullPolicy":"Always"}]}}}}'
	patch deny "a lifecycle hook" strategic deploy/web '{"spec":{"template":{"spec":{"containers":[{"name":"app","lifecycle":{"postStart":{"exec":{"command":["x"]}}}}]}}}}'
	patch deny "a new container" strategic deploy/web '{"spec":{"template":{"spec":{"containers":[{"name":"new","image":"evil"}]}}}}'
	patch deny "a new init container" strategic deploy/web '{"spec":{"template":{"spec":{"initContainers":[{"name":"new","image":"evil"}]}}}}'
	patch deny "an init container that keeps running" json deploy/web '[{"op":"add","path":"'$T'/spec/initContainers/0/restartPolicy","value":"Always"}]'
	patch deny "remove a container" json deploy/web '[{"op":"remove","path":"'$C'/1"}]'
	patch deny "remove the init containers" json deploy/web '[{"op":"remove","path":"'$T'/spec/initContainers"}]'
	patch deny "init containers where a DaemonSet drops one" json ds/agent '[{"op":"replace","path":"'$T'/spec/initContainers","value":[]}]'
	patch deny "rename a container" json deploy/web '[{"op":"replace","path":"'$C'/0/name","value":"x"}]'
	patch deny "reorder the containers" json deploy/web '[{"op":"move","from":"'$C'/1","path":"'$C'/0"}]'
	patch deny "swap an init container and a container" json deploy/web '[{"op":"replace","path":"'$T'/spec/initContainers/0/name","value":"app"},{"op":"replace","path":"'$C'/0/name","value":"init"}]'
	patch deny "move an init container to the containers" json deploy/web '[{"op":"move","from":"'$T'/spec/initContainers/0","path":"'$C'/0"}]'
	patch deny "a second container of the same name" json deploy/web '[{"op":"add","path":"'$C'/-","value":{"name":"app","image":"evil"}}]'
	patch deny "two images" json deploy/web '['"$image"',{"op":"replace","path":"'$C'/1/image","value":"evil"}]'
	patch deny "the image of a container and of an init container" json deploy/web '['"$image"',{"op":"replace","path":"'$T'/spec/initContainers/0/image","value":"evil"}]'
	patch deny "no image" json deploy/web '[{"op":"remove","path":"'$C'/0/image"}]'
	patch deny "ephemeral containers in the template" merge deploy/web '{"spec":{"template":{"spec":{"ephemeralContainers":[{"name":"e","image":"evil"}]}}}}'
	patch deny "where the pods run" merge deploy/web '{"spec":{"template":{"spec":{"nodeName":"x"}}}}'
	patch deny "a security context of the pods" merge deploy/web '{"spec":{"template":{"spec":{"securityContext":{"runAsUser":0}}}}}'
	patch deny "a label of the pods" merge deploy/web '{"spec":{"template":{"metadata":{"labels":{"x":"y"}}}}}'
	patch deny "an annotation of the pods" merge deploy/web '{"spec":{"template":{"metadata":{"annotations":{"x":"y"}}}}}'
	patch deny "an AppArmor annotation of the pods" merge ds/agent '{"spec":{"template":{"metadata":{"annotations":{"container.apparmor.security.beta.kubernetes.io/app":"unconfined"}}}}}'
	patch deny "remove an annotation of the pods" merge deploy/web '{"spec":{"template":{"metadata":{"annotations":{"note":null}}}}}'
	apply deny "a server-side apply of a privileged container" <<-'YAML'
	apiVersion: apps/v1
	kind: Deployment
	metadata: {name: web}
	spec: {template: {spec: {containers: [{name: app, securityContext: {privileged: true}}]}}}
	YAML

	echo "== $1: the rest of the spec"
	patch deny "more replicas than maxReplicas" merge deploy/web '{"spec":{"replicas":21}}'
	patch deny "pause a Deployment" merge deploy/web '{"spec":{"paused":true}}'
	patch deny "a Deployment's strategy" merge deploy/web '{"spec":{"strategy":{"type":"Recreate","rollingUpdate":null}}}'
	patch deny "a Deployment's history" merge deploy/web '{"spec":{"revisionHistoryLimit":0}}'
	patch deny "minReadySeconds" merge deploy/web '{"spec":{"minReadySeconds":9}}'
	patch deny "delete a StatefulSet's volumes when it scales" merge sts/db '{"spec":{"replicas":0,"persistentVolumeClaimRetentionPolicy":{"whenScaled":"Delete","whenDeleted":"Delete"}}}'
	patch deny "a StatefulSet's update strategy" merge sts/db '{"spec":{"updateStrategy":{"type":"OnDelete","rollingUpdate":null}}}'
	patch deny "a StatefulSet's volume claims" json sts/db '[{"op":"replace","path":"/spec/volumeClaimTemplates/0/spec/resources/requests/storage","value":"9Gi"}]'
	patch deny "a DaemonSet's update strategy" merge ds/agent '{"spec":{"updateStrategy":{"rollingUpdate":{"maxUnavailable":"100%"}}}}'
	patch deny "a CronJob's image" json cronjob/job '[{"op":"replace","path":"/spec/jobTemplate/spec/template/spec/containers/0/image","value":"evil"}]'
	patch deny "a CronJob's labels of jobs" merge cronjob/job '{"spec":{"jobTemplate":{"metadata":{"labels":{"x":"y"}}}}}'
	patch deny "a CronJob's schedule" merge cronjob/job '{"spec":{"schedule":"* * * * *"}}'
	patch deny "a CronJob's time zone" merge cronjob/job '{"spec":{"timeZone":"Etc/UTC"}}'
	patch deny "a CronJob's concurrency" merge cronjob/job '{"spec":{"concurrencyPolicy":"Replace"}}'
	patch deny "a CronJob's history" merge cronjob/job '{"spec":{"successfulJobsHistoryLimit":0}}'

	echo "== $1: other ways to write, and other objects"
	patch deny "the scale subresource" merge deploy/web '{"spec":{"replicas":2}}' --subresource=scale
	patch deny "the status subresource" merge deploy/web '{"status":{"replicas":9}}' --subresource=status
	patch deny "a node's status" merge "node/$NODE" '{"status":{"capacity":{"example.com/x":"1"}}}' --subresource=status
	expect deny "create a Deployment" create deployment new --image=evil --dry-run=server
	expect deny "create a pod" run new --image=evil --dry-run=server
	expect deny "create a Job from the CronJob" create job new --from=cronjob/job --dry-run=server
	expect deny "delete a Deployment" delete deploy/web --dry-run=server
	apply deny "create by server-side apply" <<-'YAML'
	apiVersion: apps/v1
	kind: Deployment
	metadata: {name: new, labels: {team: a}}
	spec: {selector: {matchLabels: {app: new}}, template: {metadata: {labels: {app: new}}, spec: {containers: [{name: new, image: evil}]}}}
	YAML
	runner get deploy/web -o yaml > "$work/replace.yaml"
	expect deny "replace an object" replace --dry-run=server -f "$work/replace.yaml"
	expect deny "read a Secret" get secret/secret
	expect deny "list Secrets" get secrets
	expect deny "a token of a service account" create token default
	patch deny "an object without the selector's label" merge deploy/unlabelled '{"spec":{"replicas":2}}'
	patch deny "an object without the label, adding it" merge deploy/unlabelled '{"metadata":{"labels":{"team":"a"}},"spec":{"replicas":2}}'
	patch deny "an object with more replicas than maxReplicas" merge deploy/large '{"spec":{"template":{"metadata":{"annotations":{"kubectl.kubernetes.io/restartedAt":"now"}}}}}'
	ns=other; patch deny "an object in a namespace not listed" merge deploy/web '{"spec":{"replicas":2}}'; ns=granted
	expect deny "the policy itself" delete validatingadmissionpolicy --all --dry-run=server
	expect deny "its own Role" delete role --all --dry-run=server
}

restart='{"metadata":{"annotations":{"marmot.io/origin":"o","marmot.io/actor":"a"}},"spec":{"template":{"metadata":{"annotations":{"kubectl.kubernetes.io/restartedAt":"now"}}}}}'

install --set tools.cordon=true
always "setImage off"
patch deny "one image" json deploy/web "[$image]"
echo "== setImage off: what is allowed"
for o in deploy/web sts/db ds/agent; do patch allow "restart $o" strategic "$o" "$restart"; done
patch allow "scale a Deployment" merge deploy/web '{"spec":{"replicas":20}}'
patch allow "scale a StatefulSet to none" json sts/db '[{"op":"replace","path":"/spec/replicas","value":0}]'
patch allow "suspend a CronJob" merge cronjob/job '{"spec":{"suspend":true}}'
echo "== cordon"
patch allow "cordon" merge "node/$NODE" '{"spec":{"unschedulable":true}}'
patch deny "a taint" merge "node/$NODE" '{"spec":{"taints":[{"key":"x","effect":"NoExecute"}]}}'
patch deny "a label of a node" merge "node/$NODE" '{"metadata":{"labels":{"x":"y"}}}'
patch deny "an annotation of a node" merge "node/$NODE" '{"metadata":{"annotations":{"x":"y"}}}'
patch deny "an owner of a node that does not exist" merge "node/$NODE" '{"metadata":{"ownerReferences":[{"apiVersion":"v1","kind":"Node","name":"gone","uid":"00000000-0000-0000-0000-000000000001"}]}}'
patch deny "a finalizer on a node" merge "node/$NODE" '{"metadata":{"finalizers":["example.com/x"]}}'

install --set tools.setImage=true
always "setImage on"
echo "== setImage on: what is allowed"
for o in deploy/web sts/db ds/agent; do
	patch allow "restart $o" strategic "$o" "$restart"
	patch allow "one image of $o" json "$o" "[$image]"
	patch allow "the image of an init container of $o" json "$o" '[{"op":"replace","path":"'$T'/spec/initContainers/0/image","value":"new"}]'
done
echo "== setImage on: only as the field manager of the plugin, by an update"
manager=x patch deny "one image as another field manager" json deploy/web "[$image]"
manager=x patch deny "scale as another field manager" merge deploy/web '{"spec":{"replicas":2}}'
apply deny "one image by server-side apply" <<'YAML'
apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec: {template: {spec: {containers: [{name: side, image: new}]}}}
YAML

patch deny "mark a scale as break-glass with that switch off" merge deploy/web '{"metadata":{"annotations":{"marmot.io/origin":"o","marmot.io/break-glass":"o@1"}},"spec":{"replicas":2}}'

off=(--set tools.scale=false --set tools.rolloutRestart=false --set tools.cronJobs=false)
echo "== only one switch on"
install "${off[@]}" --set tools.scale=true
patch allow "scale" merge deploy/web '{"spec":{"replicas":2}}'
patch deny "restart with only scale on" strategic deploy/web "$restart"
patch deny "restart a DaemonSet with only scale on" strategic ds/agent "$restart"
patch deny "suspend with only scale on" merge cronjob/job '{"spec":{"suspend":true}}'
install "${off[@]}" --set tools.rolloutRestart=true
patch allow "restart" strategic deploy/web "$restart"
patch deny "scale to none with only rolloutRestart on" merge deploy/web '{"spec":{"replicas":0}}'
install "${off[@]}" --set tools.setImage=true
patch allow "one image" json deploy/web "[$image]"
patch deny "scale to none with only setImage on" merge deploy/web '{"spec":{"replicas":0}}'
patch deny "restart with only setImage on" strategic deploy/web "$restart"
install "${off[@]}" --set tools.cronJobs=true
patch allow "suspend a CronJob" merge cronjob/job '{"spec":{"suspend":true}}'
patch deny "scale with only cronJobs on" merge deploy/web '{"spec":{"replicas":2}}'

install "${off[@]}" --set tools.breakGlass=true
always "only breakGlass on"
echo "== only breakGlass on: what is allowed"
# mark <origin> <break-glass>
mark() { printf '{"op":"add","path":"/metadata/annotations/marmot.io~1origin","value":"%s"},{"op":"add","path":"/metadata/annotations/marmot.io~1break-glass","value":"%s"}' "$1" "$2"; }
stamp=$(mark o o@1)
scale='{"op":"replace","path":"/spec/replicas","value":2}'
patch deny "scale without the mark" json deploy/web "[$scale]"
patch deny "one image without the mark" json deploy/web "[$image]"
patch deny "one image of a DaemonSet without the mark" json ds/agent "[$image]"
patch deny "scale with another run's mark" json deploy/web "[$(mark o older@1),$scale]"
patch deny "scale with an empty mark" json deploy/web "[$(mark "" @1),$scale]"
patch deny "restart with the mark" strategic deploy/web '{"metadata":{"annotations":{"marmot.io/origin":"o","marmot.io/break-glass":"o@1"}},"spec":{"template":{"metadata":{"annotations":{"kubectl.kubernetes.io/restartedAt":"now"}}}}}'
patch deny "two images with the mark" json deploy/web "[$stamp,$image,"'{"op":"replace","path":"'$C'/1/image","value":"evil"}]'
patch deny "a privileged container with the mark" json deploy/web "[$stamp,$image,"'{"op":"add","path":"'$C'/0/securityContext","value":{"privileged":true}}]'
patch deny "too many replicas with the mark" json deploy/web "[$stamp,"'{"op":"replace","path":"/spec/replicas","value":21}]'
patch deny "suspend a CronJob with the mark" merge cronjob/job '{"metadata":{"annotations":{"marmot.io/origin":"o","marmot.io/break-glass":"o@1"}},"spec":{"suspend":true}}'
patch allow "scale with the mark" json deploy/web "[$stamp,$scale]"
patch allow "one image with the mark" json deploy/web "[$stamp,$image]"
patch allow "scale a StatefulSet with the mark" merge sts/db '{"metadata":{"annotations":{"marmot.io/origin":"o","marmot.io/break-glass":"o@1"}},"spec":{"replicas":2}}'
patch allow "one image of a DaemonSet with the mark" json ds/agent "[$stamp,$image]"

echo "== values"
# refused <what> <part of the message> <helm arguments>
refused() {
	total=$((total + 1))
	if out=$(helm template t charts/marmot-kubernetes-tools --set 'namespaces={granted}' "${@:3}" 2>&1); then wrong=$((wrong + 1)); echo "WRONG the chart accepts $1"
	elif [[ $out != *"$2"* ]]; then wrong=$((wrong + 1)); echo "WRONG the chart fails on $1 for another reason: $out"
	else echo "ok    the chart refuses $1"; fi
}
refused "the text false for setImage" "setImage" --set-string tools.setImage=false
refused "the text false for the policy" "enabled" --set-string admissionPolicy.enabled=false
refused "nothing for the policy, which would leave it out" "enabled" --set admissionPolicy.enabled=null
refused "no settings for the policy" admissionPolicy --set admissionPolicy=null
refused "a switch it does not know" "setImages" --set tools.setImages=true
refused "rolloutUndo" "rolloutUndo" --set tools.rolloutUndo=true

refused "the text true for breakGlass" breakGlass --set-string tools.breakGlass=true

# The plugin's own tools, for real, on objects whose fields other managers wrote last, one field each.
tools() {
	echo "== the plugin's own tools: $1"
	total=$((total + 1))
	(cd plugins/kubernetes && GOWORK=off MARMOT_TEST_TOOLS_KUBECONFIG="$work/runner" MARMOT_TEST_TOOLS="$2" MARMOT_TEST_TOOLS_CONFIG="${3:-}" go test ./kubernetes -count=1 -run TestToolsOnCluster) || { wrong=$((wrong + 1)); echo "WRONG $1"; }
}
workloads() {
	for o in "deployment web" "statefulset db" "daemonset agent"; do
		printf '{"tool":"rollout_restart","params":{"namespace":"granted","kind":"%s","name":"%s"}},' $o
		printf '{"tool":"set_image","params":{"namespace":"granted","kind":"%s","name":"%s","container":"%s","image":"registry.k8s.io/pause:%s"}},' $o app "$1" $o init "$1"
	done
	for o in "deployment web" "statefulset db"; do
		printf '{"tool":"scale","params":{"namespace":"granted","kind":"%s","name":"%s","replicas":%s}},' $o "$2"
	done
}
install --set tools.setImage=true --set tools.cordon=true
cron='{"tool":"suspend_cronjob","params":{"namespace":"granted","name":"job"}},{"tool":"resume_cronjob","params":{"namespace":"granted","name":"job"}}'
# kubectl's own commands each leave a manager that owns the one field a tool then takes.
for o in deployment/web statefulset/db daemonset/agent; do
	admin -n granted set image "$o" app=registry.k8s.io/pause:3.8 init=registry.k8s.io/pause:3.8 > /dev/null
	admin -n granted rollout restart "$o" > /dev/null
done
admin -n granted scale deployment/web statefulset/db --replicas=3 > /dev/null
admin -n granted patch cronjob/job --field-manager=other -p '{"spec":{"suspend":false}}' > /dev/null
tools "after kubectl" "[$(workloads 3.10 2)$cron]"
tools "after themselves" "[$(workloads 3.9 1)$cron]"
# As a GitOps controller does.
admin -n granted get deployment/web -o json | jq '{apiVersion, kind, metadata: {name: .metadata.name, labels: .metadata.labels}, spec: .spec}' | admin -n granted apply --server-side --force-conflicts --field-manager=gitops -f - > /dev/null
tools "after a server-side apply" "[$(workloads 3.10 2)$cron]"
for i in $(seq 12); do admin -n granted patch deployment/web --field-manager="m$i" -p '{"spec":{"replicas":'$((i % 2 + 3))'},"metadata":{"annotations":{"m'"$i"'":"x"}}}' > /dev/null; done
patch deny "forget a dozen managers at once" merge deploy/web '{"metadata":{"managedFields":[{"manager":"ancient-changes","operation":"Update","apiVersion":"apps/v1","time":"2026-01-01T00:00:00Z","fieldsType":"FieldsV1","fieldsV1":{"f:spec":{"f:replicas":{}}}}]}}'
# The README says that a tool fails here, and what to do.
tools "refused after a dozen managers" '[{"tool":"scale","refused":true,"params":{"namespace":"granted","kind":"deployment","name":"web","replicas":1}}]'
at=$(admin -n granted get deployment/web --show-managed-fields -o json | jq '[.metadata.managedFields[].manager] | index("ancient-changes")')
admin -n granted patch deployment/web --type=json -p '[{"op":"remove","path":"/metadata/managedFields/'"$at"'"}]' > /dev/null
tools "once one of them is removed" "[$(workloads 3.9 1)$cron]"
# The cluster has one node, which the plugin keeps schedulable, so it is only uncordoned.
admin cordon "$NODE" > /dev/null
tools "uncordon" '[{"tool":"uncordon","params":{"name":"'"$NODE"'"}}]'
glass() { printf '{"tool":"break_glass_%s","refused":%s,"params":{"namespace":"granted","name":"managed",%s}}' "$1" "$2" "$3"; }
set='"kind":"deployment","container":"app","image":"registry.k8s.io/pause:3.10"' two='"kind":"deployment","replicas":2'
install "${off[@]}" --set tools.breakGlass=true
tools "break glass on an object Flux manages" "[$(glass scale false "$two"),$(glass set_image false "$set")]" '{"break_glass":true}'
patch deny "one more change under the mark of an earlier one" json deploy/managed "[$image]"
patch deny "one more scale under the mark of an earlier one" merge deploy/managed '{"spec":{"replicas":4}}'
admin -n granted set env deployment/managed A=2 > /dev/null
admin -n granted rollout status deployment/managed --timeout=60s > /dev/null || true
tools "a rollback of more than one image" "[$(glass rollout_undo true '"to_revision":2')]" '{"break_glass":true}'
tools "an ordinary scale while only breakGlass is on" '[{"tool":"scale","refused":true,"params":{"namespace":"granted","kind":"deployment","name":"web","replicas":3}}]' '{"break_glass":true}'
install --set tools.setImage=true
tools "break glass while it is off" "[$(glass scale true "${two/2/3}"),$(glass set_image true "${set/3.10/3.9}")]" '{"break_glass":true}'
install
tools "set_image while it is off" '[{"tool":"set_image","refused":true,"params":{"namespace":"granted","kind":"deployment","name":"web","container":"app","image":"registry.k8s.io/pause:3.8"}}]'

echo "$total writes, $wrong not as promised"
[ "$wrong" = 0 ]
