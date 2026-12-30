// Package world makes a small company's two clusters and its Grafana, and writes down by code what is true of them: which things belong together, what the evidence for that is, and which look as if they did and don't. Nothing in it reads Marmot, so the truth is never Marmot's own output.
package world

import (
	"fmt"
	"slices"
	"strings"
)

// Thing is something Marmot catalogues, by the provider, the type and the name its plugin's documentation gives it.
type Thing struct {
	Provider string `json:"provider"`
	Type     string `json:"type"`
	Name     string `json:"name"`
}

func (t Thing) String() string { return t.Type + " " + t.Name }

// Link is two things that belong together. A link has no direction here, since how Marmot stores one isn't settled.
type Link struct {
	Kind     string `json:"kind"`
	A        Thing  `json:"a"`
	B        Thing  `json:"b"`
	Evidence string `json:"evidence"`
}

// Kind is a kind of link. One with a bar is what the feature is for, and one without shows that the checker sees the links a plugin draws inside its own source.
type Kind struct {
	Name string `json:"name"`
	// Bar is the least share of the true links that must be found
	Bar  float64 `json:"bar,omitempty"`
	Says string  `json:"says"`
}

// The kinds of links.
const (
	ServedBy    = "served by"
	WatchedRule = "rule watches"
	WatchedView = "dashboard watches"
	ShownOn     = "rule shown on"
	ReachedAt   = "reached at"
	Contains    = "contains"
	RoutesTo    = "routes to"
	Deploys     = "deploys"
	FeedsFrom   = "reads from"
)

var kinds = []Kind{
	{ServedBy, 0.8, "a data source and the Service its address names"},
	{WatchedRule, 0.8, "an alert rule and the namespace or workload its query names"},
	{WatchedView, 0.8, "a dashboard and the namespace or workload its queries name"},
	{ShownOn, 0.8, "an alert rule and the dashboard its annotation names"},
	{ReachedAt, 0.8, "a route for a name on the internet and the Service behind it"},
	{Contains, 0, "a cluster, a namespace or a dashboard and what is in it"},
	{RoutesTo, 0, "a Service and the workload its selector picks"},
	{Deploys, 0, "a Flux Kustomization and what it applies"},
	{FeedsFrom, 0, "a source and what reads it, inside Flux or inside Grafana"},
}

// Trap is something that looks like a link and isn't one.
type Trap struct {
	Name string `json:"name"`
	From Thing  `json:"from"`
	// Says is the address or the query as it is written there
	Says string `json:"says"`
	// Tempts are the things a careless reader would link it to. A link to anything else that isn't true counts as wrong too.
	Tempts []Thing `json:"tempts"`
	Why    string  `json:"why"`
}

// Pointer names something that no source Marmot reads answers to.
type Pointer struct {
	From Thing  `json:"from"`
	Says string `json:"says"`
}

// Truth is what is true of the made clusters.
type Truth struct {
	Kinds []Kind `json:"kinds"`
	Links []Link `json:"links"`
	// Allowed are links that are true and that nobody has to find, such as a panel's beside its dashboard's.
	Allowed []Link `json:"allowed"`
	Traps   []Trap `json:"traps"`
	// Outside are the pointers to what isn't connected.
	Outside []Pointer `json:"outside"`
	// Everything are the alert rules whose queries name no namespace, so that they hold for all of them.
	Everything []Thing `json:"everything"`
	// Unnamed are the namespaces of the home cluster that no alert rule names.
	Unnamed []Thing `json:"unnamed"`
	// Later are the traps that the suite sets once the links have been judged.
	Later     []Later    `json:"later"`
	Questions []Question `json:"questions"`
}

// object is a Kubernetes object as its manifest has it.
type object = map[string]any

// cluster is one cluster and what is in it.
type cluster struct {
	name       string
	objects    []object
	namespaces []string
	services   []*service
	workloads  []*workload
}

type workload struct {
	Thing
	cluster         *cluster
	namespace, name string
	image           string
	labels          map[string]any
}

type service struct {
	Thing
	namespace, name string
	port            int
	ip              string
	runs            *workload
}

// host is the Service's name inside its cluster, written as far out as asked for: svc, or svc.cluster.local.
func (s *service) host(end string) string {
	return strings.TrimSuffix(s.name+"."+s.namespace+"."+end, ".")
}

func (s *service) at(end string) string { return fmt.Sprintf("%s:%d", s.host(end), s.port) }

// kustomization is a Flux Kustomization, which stamps what it applies.
type kustomization struct {
	Thing
	name, path string
}

func kube(c *cluster, typ string, parts ...string) Thing {
	return Thing{"Kubernetes", typ, strings.Join(append([]string{c.name}, parts...), "/")}
}

func grafana(typ string, parts ...string) Thing {
	return Thing{"Grafana", typ, strings.Join(parts, "/")}
}

// World is the two clusters, the Grafana and the truth about them.
type World struct {
	Truth    Truth
	clusters []*cluster
	stores   []*store
	boards   []*board
	rules    []*rule
	// statuses are what a controller would have written on objects that nothing controls here
	statuses []status
	exposed  []exposed
}

type status struct {
	cluster, kind, namespace, name string
	patch                          object
}

func (w *World) link(kind string, a, b Thing, evidence string) {
	w.Truth.Links = append(w.Truth.Links, Link{kind, a, b, evidence})
}

func (w *World) allow(kind string, a, b Thing, evidence string) {
	w.Truth.Allowed = append(w.Truth.Allowed, Link{kind, a, b, evidence})
}

func (w *World) cluster(name string) *cluster {
	c := &cluster{name: name}
	w.clusters = append(w.clusters, c)
	// Every cluster has it, and nothing here is in it
	w.contains(kube(c, "Cluster"), kube(c, "Namespace", "default"))
	c.namespaces = append(c.namespaces, "default")
	return c
}

func (w *World) contains(a, b Thing) { w.link(Contains, a, b, "one is in the other") }

func (w *World) namespace(c *cluster, name string, labels object) {
	c.namespaces = append(c.namespaces, name)
	c.objects = append(c.objects, object{"apiVersion": "v1", "kind": "Namespace", "metadata": object{"name": name, "labels": labels}})
	w.contains(kube(c, "Cluster"), kube(c, "Namespace", name))
}

// inNamespace gives an object its place and the labels of the Kustomization that applies it, if one does.
func inNamespace(ns, name string, by *kustomization, more object) object {
	labels := object{}
	for k, v := range more {
		labels[k] = v
	}
	if by != nil {
		labels["kustomize.toolkit.fluxcd.io/name"], labels["kustomize.toolkit.fluxcd.io/namespace"] = by.name, "flux-system"
	}
	return object{"name": name, "namespace": ns, "labels": labels}
}

// workload makes a Deployment or a StatefulSet. It has no replicas, so nothing is ever scheduled or pulled.
func (w *World) workload(c *cluster, kind, ns, name, image string, by *kustomization, labels object) *workload {
	app := object{"app": name}
	spec := object{"replicas": 0, "selector": object{"matchLabels": app}, "template": object{"metadata": object{"labels": app}, "spec": object{"containers": []object{{"name": name, "image": image}}}}}
	if kind == "StatefulSet" {
		spec["serviceName"] = name
	}
	x := &workload{Thing: kube(c, kind, ns, name), cluster: c, namespace: ns, name: name, image: image, labels: labels}
	c.objects = append(c.objects, object{"apiVersion": "apps/v1", "kind": kind, "metadata": inNamespace(ns, name, by, labels), "spec": spec})
	c.workloads = append(c.workloads, x)
	w.contains(kube(c, "Namespace", ns), x.Thing)
	if by != nil {
		w.link(Deploys, by.Thing, x.Thing, "Flux's labels on it")
	}
	return x
}

// service makes a Service in front of a workload, on an address of its own where ip names one.
func (w *World) service(x *workload, port, target int, ip string, by *kustomization) *service {
	c, spec := x.cluster, object{"selector": object{"app": x.name}, "ports": []object{{"port": port, "targetPort": target, "protocol": "TCP"}}}
	if ip != "" {
		spec["clusterIP"] = ip
	}
	s := &service{Thing: kube(c, "Service", x.namespace, x.name), namespace: x.namespace, name: x.name, port: port, ip: ip, runs: x}
	c.objects = append(c.objects, object{"apiVersion": "v1", "kind": "Service", "metadata": inNamespace(x.namespace, x.name, by, nil), "spec": spec})
	c.services = append(c.services, s)
	w.contains(kube(c, "Namespace", x.namespace), s.Thing)
	w.link(RoutesTo, s.Thing, x.Thing, "the Service's selector")
	if by != nil {
		w.link(Deploys, by.Thing, s.Thing, "Flux's labels on it")
	}
	return s
}

// app is a Deployment with a Service of its name.
func (w *World) app(c *cluster, ns, name, image string, port int, by *kustomization, labels object) *service {
	return w.service(w.workload(c, "Deployment", ns, name, image, by, labels), port, port, "", by)
}

// stateful is app with a StatefulSet.
func (w *World) stateful(c *cluster, ns, name, image string, port int, ip string, by *kustomization) *service {
	return w.service(w.workload(c, "StatefulSet", ns, name, image, by, nil), port, port, ip, by)
}

// exposed is a Service with an address outside the cluster.
type exposed struct {
	Thing
	ip string
}

// loadBalancer puts a Service on an address outside the cluster, as a cloud or MetalLB would.
func (w *World) loadBalancer(s *service, c *cluster, ip string) {
	for _, o := range c.objects {
		meta := o["metadata"].(object)
		if o["kind"] == "Service" && meta["name"] == s.name && meta["namespace"] == s.namespace {
			o["spec"].(object)["type"] = "LoadBalancer"
		}
	}
	w.exposed = append(w.exposed, exposed{s.Thing, ip})
	w.statuses = append(w.statuses, status{c.name, "service", s.namespace, s.name, object{"status": object{"loadBalancer": object{"ingress": []object{{"ip": ip}}}}}})
}

// externalName is a Service that is only another name for somewhere else, and serves nothing.
func (w *World) externalName(c *cluster, ns, name, to string) *service {
	s := &service{Thing: kube(c, "Service", ns, name), namespace: ns, name: name}
	c.objects = append(c.objects, object{"apiVersion": "v1", "kind": "Service", "metadata": inNamespace(ns, name, nil, nil), "spec": object{"type": "ExternalName", "externalName": to}})
	w.contains(kube(c, "Namespace", ns), s.Thing)
	return s
}

// repository is a Flux GitRepository, whose own repository isn't connected to Marmot.
func (w *World) repository(c *cluster, name, address string) Thing {
	r := kube(c, "GitRepository", "flux-system", name)
	c.objects = append(c.objects, object{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "GitRepository", "metadata": inNamespace("flux-system", name, nil, nil), "spec": object{"interval": "5m", "url": address, "ref": object{"branch": "main"}}, "status": ready()})
	w.contains(kube(c, "Namespace", "flux-system"), r)
	w.Truth.Outside = append(w.Truth.Outside, Pointer{r, address})
	return r
}

func (w *World) kustomization(c *cluster, from Thing, name, path string) *kustomization {
	k := &kustomization{kube(c, "Kustomization", "flux-system", name), name, path}
	source := from.Name[strings.LastIndex(from.Name, "/")+1:]
	c.objects = append(c.objects, object{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization", "metadata": inNamespace("flux-system", name, nil, nil), "spec": object{"interval": "10m", "path": path, "prune": true, "sourceRef": object{"kind": "GitRepository", "name": source}}, "status": ready()})
	w.contains(kube(c, "Namespace", "flux-system"), k.Thing)
	w.link(FeedsFrom, from, k.Thing, "the Kustomization's sourceRef")
	return k
}

func ready() object {
	return object{"conditions": []object{{"type": "Ready", "status": "True", "reason": "Succeeded", "message": "Applied", "lastTransitionTime": "2026-12-01T08:00:00Z"}}}
}

// cronJob makes a suspended CronJob.
func (w *World) cronJob(c *cluster, ns, name, image string) {
	c.objects = append(c.objects, object{"apiVersion": "batch/v1", "kind": "CronJob", "metadata": inNamespace(ns, name, nil, nil), "spec": object{"schedule": "0 2 * * *", "suspend": true, "jobTemplate": object{"spec": object{"template": object{"spec": object{"restartPolicy": "Never", "containers": []object{{"name": name, "image": image}}}}}}}})
	w.contains(kube(c, "Namespace", ns), kube(c, "CronJob", ns, name))
}

// route sends a name on the internet to a Service, by an Ingress or a Gateway API HTTPRoute. s is nil where the Service it names isn't there.
func (w *World) route(c *cluster, kind, ns, name, host, to string, port int, s *service) Thing {
	r := kube(c, kind, ns, name)
	o := object{"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "metadata": inNamespace(ns, name, nil, nil), "spec": object{
		"ingressClassName": "traefik", "rules": []object{{"host": host, "http": object{"paths": []object{{"path": "/", "pathType": "Prefix", "backend": object{"service": object{"name": to, "port": object{"number": port}}}}}}}},
	}}
	if kind == "HTTPRoute" {
		o["apiVersion"], o["kind"], o["spec"] = "gateway.networking.k8s.io/v1", kind, object{"hostnames": []string{host}, "parentRefs": []object{{"name": "public"}}, "rules": []object{{"backendRefs": []object{{"name": to, "port": port}}}}}
	}
	c.objects = append(c.objects, o)
	w.allow(Contains, kube(c, "Namespace", ns), r, "one is in the other")
	if s != nil {
		w.link(ReachedAt, r, s.Thing, "the "+kind+" for "+host+" names the Service")
		w.allow(ReachedAt, r, s.runs.Thing, "through the Service")
	}
	return r
}

// Things are everything the truth speaks of, each once.
func (t *Truth) Things() []Thing {
	var out []Thing
	add := func(things ...Thing) {
		for _, x := range things {
			if x != (Thing{}) && !slices.Contains(out, x) {
				out = append(out, x)
			}
		}
	}
	for _, l := range slices.Concat(t.Links, t.Allowed) {
		add(l.A, l.B)
	}
	for _, x := range t.Traps {
		add(append(slices.Clone(x.Tempts), x.From)...)
	}
	return out
}
