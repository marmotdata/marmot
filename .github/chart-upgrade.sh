#!/bin/bash
# Upgrades a release made with an earlier chart to this one, on a kind cluster of its own, with Helm 3 and with both ways Helm 4 applies. Marmot itself need not become ready: what broke before was refused by the API server or by Helm.
set -euo pipefail

FROM=https://marmotdata.github.io/charts/marmot/marmot-1.6.9.tgz # the last published chart whose ServiceAccount is a hook
HELM3=alpine/helm:3.22.2@sha256:2dba0a1e8a094be67eeb5e816998dcf21d7ca3b717382f85a14263824bcc2cca
HELM4=alpine/helm:4.3.3@sha256:7a67b35df96f2ebc295072d4748a82853224c8ea70eed5aaddc107482d0589ba
CLUSTER=marmot-chart-upgrade

cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -r "$work"' EXIT
kind create cluster --name "$CLUSTER" --kubeconfig "$work/kubeconfig" --wait 120s
# Only now, so a cluster of this name that was there before is left alone.
trap 'kind delete cluster --name "$CLUSTER" --kubeconfig "$work/kubeconfig"; rm -r "$work"' EXIT
kind get kubeconfig --name "$CLUSTER" --internal > "$work/internal"
chmod 755 "$work"
chmod 644 "$work/internal"

kube() { kubectl --kubeconfig "$work/kubeconfig" -n "$ns" "$@"; }
helm() {
	echo "--- $ns: helm $*"
	docker run --rm --network kind -v "$PWD/charts:/charts:ro" -v "$work/internal:/kubeconfig:ro" "$image" --kubeconfig /kubeconfig -n "$ns" "$@" > "$work/out" 2>&1 || { cat "$work/out"; exit 1; }
}
values=(--set autoscaling.enabled=false --set replicaCount=1 --set postgresql.enabled=false)
persistence=(--set plugins.persistence.enabled=true)

for ns in helm3 helm4-client helm4-server; do
	case $ns in
		helm3) image=$HELM3 apply=() ;;
		helm4-client) image=$HELM4 apply=(--server-side=false) ;;
		helm4-server) image=$HELM4 apply=(--server-side=true) ;;
	esac
	kube create namespace "$ns"

	helm install m "$FROM" --skip-crds "${apply[@]}" "${values[@]}"
	account=$(kube get serviceaccount m-marmot -o jsonpath='{.metadata.uid}')
	helm upgrade m /charts/marmot "${apply[@]}" "${values[@]}"
	helm upgrade m /charts/marmot "${apply[@]}" "${values[@]}" "${persistence[@]}"
	helm rollback m 1 "${apply[@]}"
	helm upgrade m /charts/marmot "${apply[@]}" "${values[@]}"
	# The command the chart's notes give, after which the release owns the account. A rollback to before that must not delete it.
	kube annotate serviceaccount m-marmot meta.helm.sh/release-name=m "meta.helm.sh/release-namespace=$ns"
	helm upgrade m /charts/marmot "${apply[@]}" "${values[@]}" --set serviceAccount.annotations.example=set
	[ "$(kube get serviceaccount m-marmot -o jsonpath='{.metadata.annotations.example}')" = set ] || { echo "$ns: the ServiceAccount was not taken over"; exit 1; }
	helm rollback m 1 "${apply[@]}"
	# A new account under the same name would end the access of running pods.
	[ "$(kube get serviceaccount m-marmot -o jsonpath='{.metadata.uid}')" = "$account" ] || { echo "$ns: the ServiceAccount was replaced"; exit 1; }

	# A release that starts with this chart, also when an earlier one of the same name left its ServiceAccount. It is named n, which is a boolean in YAML unless the chart quotes it.
	helm install n /charts/marmot --skip-crds "${apply[@]}" "${values[@]}"
	helm upgrade n /charts/marmot "${apply[@]}" "${values[@]}" "${persistence[@]}"
	helm uninstall n
	helm install n /charts/marmot --skip-crds "${apply[@]}" "${values[@]}"
done
echo "chart upgrades: all passed"
