package world

import (
	"encoding/json"
	"fmt"
	"slices"
)

// Manifests are the objects of one cluster as a list that kubectl applies, with the types of Flux and the Gateway API that they need first. The types are bare ones of our own, since only their names matter here.
func (w *World) Manifests(name string) (types, objects []byte) {
	c := w.clusters[slices.IndexFunc(w.clusters, func(c *cluster) bool { return c.name == name })]
	crds := []object{
		crd("source.toolkit.fluxcd.io", "GitRepository", "gitrepositories"), crd("kustomize.toolkit.fluxcd.io", "Kustomization", "kustomizations"), crd("gateway.networking.k8s.io", "HTTPRoute", "httproutes"),
		// Kubernetes lets everyone with the view role read a type only once a role says so
		{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole", "metadata": object{"name": "view-custom", "labels": object{"rbac.authorization.k8s.io/aggregate-to-view": "true"}}, "rules": []object{{"apiGroups": []string{"source.toolkit.fluxcd.io", "kustomize.toolkit.fluxcd.io", "gateway.networking.k8s.io"}, "resources": []string{"*"}, "verbs": []string{"get", "list", "watch"}}}},
		{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": object{"name": Account, "namespace": "default"}},
		{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding", "metadata": object{"name": Account}, "roleRef": object{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "view"}, "subjects": []object{{"kind": "ServiceAccount", "name": Account, "namespace": "default"}}},
	}
	return list(crds), list(c.objects)
}

// Account is the service account that Marmot reads each cluster as, with the view role.
const Account = "marmot-links"

func list(items []object) []byte {
	return encode(object{"apiVersion": "v1", "kind": "List", "items": items})
}

func encode(v any) []byte {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic(err)
	}
	return b
}

func crd(group, kind, plural string) object {
	return object{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
		"metadata": object{"name": plural + "." + group, "annotations": object{"api-approved.kubernetes.io": "unapproved, a bare type for a test"}},
		"spec": object{"group": group, "scope": "Namespaced", "names": object{"kind": kind, "plural": plural}, "versions": []object{{
			"name": "v1", "served": true, "storage": true, "schema": object{"openAPIV3Schema": object{"type": "object", "x-kubernetes-preserve-unknown-fields": true}},
		}}}}
}

// Patch is what a controller would have written on an object.
type Patch struct {
	Kind, Namespace, Name string
	Body                  []byte
}

// Patches are the statuses of one cluster.
func (w *World) Patches(cluster string) []Patch {
	var out []Patch
	for _, s := range w.statuses {
		if s.cluster == cluster {
			b, _ := json.Marshal(s.patch)
			out = append(out, Patch{s.kind, s.namespace, s.name, b})
		}
	}
	return out
}

// Request is one call to Grafana's HTTP API.
type Request struct {
	Method, Path string
	Body         []byte
}

// Grafana is what fills a new Grafana, in order.
func (w *World) Grafana() []Request {
	var out []Request
	for _, s := range w.stores {
		out = append(out, Request{"POST", "/api/datasources", encode(object{"uid": s.uid, "name": s.name, "type": s.kind, "access": "proxy", "url": s.url, "jsonData": object{}})})
	}
	var folders []string
	folder := func(title string) {
		if !slices.Contains(folders, title) {
			folders = append(folders, title)
			out = append(out, Request{"POST", "/api/folders", encode(object{"uid": uidOf(title), "title": title})})
		}
	}
	for _, b := range w.boards {
		folder(b.folder)
		var panels []object
		for i, p := range b.panels {
			panel := object{"id": i + 1, "title": p.title, "type": "timeseries", "gridPos": object{"h": 8, "w": 12, "x": 12 * (i % 2), "y": 8 * (i / 2)}}
			if p.store == nil {
				panel["type"], panel["options"] = "text", object{"mode": "markdown", "content": p.text}
			} else {
				source := object{"type": p.store.kind, "uid": p.store.uid}
				panel["datasource"], panel["targets"] = source, []object{{"refId": "A", "datasource": source, "expr": p.asks.text}}
			}
			panels = append(panels, panel)
		}
		out = append(out, Request{"POST", "/api/dashboards/db", encode(object{"folderUid": uidOf(b.folder), "overwrite": false, "dashboard": object{"uid": b.uid, "title": b.title, "schemaVersion": 41, "time": object{"from": "now-6h", "to": "now"}, "templating": object{"list": append([]object{}, b.variables...)}, "panels": panels}})})
	}
	for _, r := range w.rules {
		folder(r.folder)
	}
	for _, f := range folders {
		var rules []object
		for _, r := range w.rules {
			if r.folder != f {
				continue
			}
			annotations := object{}
			if r.board != nil {
				annotations["__dashboardUid__"], annotations["__panelId__"] = r.board.uid, "1"
			}
			rules = append(rules, object{"uid": r.uid, "title": r.title, "folderUID": uidOf(f), "ruleGroup": "all", "condition": "B", "for": "5m", "noDataState": "OK", "execErrState": "OK", "annotations": annotations, "data": []object{
				{"refId": "A", "relativeTimeRange": object{"from": 600, "to": 0}, "datasourceUid": r.store.uid, "model": object{"refId": "A", "instant": true, "expr": r.asks.text, "datasource": object{"type": r.store.kind, "uid": r.store.uid}}},
				{"refId": "B", "relativeTimeRange": object{"from": 0, "to": 0}, "datasourceUid": "__expr__", "model": object{"refId": "B", "type": "threshold", "expression": "A", "conditions": []object{{"evaluator": object{"type": "gt", "params": []int{0}}}}}},
			}})
		}
		if len(rules) > 0 {
			out = append(out, Request{"PUT", fmt.Sprintf("/api/v1/provisioning/folder/%s/rule-groups/all", uidOf(f)), encode(object{"title": "all", "folderUid": uidOf(f), "interval": 3600, "rules": rules})})
		}
	}
	return out
}
