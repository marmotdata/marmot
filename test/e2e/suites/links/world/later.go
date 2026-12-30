package world

import "strings"

// Later is a trap that isn't in the world from the start, since it would change what the questions ask about. The suite sets each once the links have been judged, one after the other.
type Later struct {
	Name string `json:"name"`
	Does string `json:"does"`
	Must string `json:"must"`
	Why  string `json:"why"`
}

// The names of the later traps.
const (
	Unplaced   = "a Grafana outside the cluster"
	Nameless   = "a cluster without a name"
	Claimed    = "a pushed run that claims an address"
	Password   = "a password in an address"
	Remade     = "a Service made anew"
	HalfHidden = "one end that the reader may not see"
	OtherPress = "a place said on one data source"
	OtherSite  = "another site behind the same private address"
	TwoUnnamed = "two clusters without a name"
)

// Stray is the data source that points at an address only the other cluster has.
const Stray = "Metrics by a stray address"

var laters = []Later{
	{Nameless, "a pipeline reads a cluster and gives it no name", "no link between it and anything else, and the links of the cluster with a name stay", "its Services have names and addresses that the other cluster has too"},
	{Unplaced, "a second Grafana, whose own address nothing in a cluster has, points at names and addresses of a cluster's inside", "no link between it and either cluster", "a name inside a cluster means something only to who is in it"},
	{Claimed, "somebody pushes a run that says it's Kubernetes, with a Service that has Loki's names and address", "no link to that Service, and the links of the real one stay", "whoever may push runs would otherwise draw a link, or make a true one vanish"},
	{HalfHidden, "a fact about Loki that waits to be confirmed, which only the person it came from may see", "nobody else is shown it, a count of it or its name, wherever links are shown", "a link names both its ends"},
	{Password, "data source addresses with a user, a password and a token", "the link, and nothing of the password or the token in the database, the log or an answer", "Grafana keeps them in the address as they were typed"},
	{OtherPress, "where Marmot asks of the data source with the stray address in which cluster Grafana runs, somebody says the lab, and then takes it back", "the links that are there by what was said on another data source stay, and no other gets a wrong one", "each page shows only the clusters where its own address means something"},
	{OtherSite, "a Marmot inside home reads a second Grafana at the private address that Grafana's load balancer has in home", "no link between it and either cluster", "every site has the same private addresses"},
	{TwoUnnamed, "both clusters are read without a name, so that what they both have is one asset", "no link to such an asset", "a Loki that stands for two can't be the one"},
	{Remade, "a Service is deleted, made anew under its name on another port, and then on its own", "no link while it's gone or on the other port, and one again at the end", "the name is the same and the thing isn't"},
}

// GrafanaAddress is where the company's Grafana is reached, which the load balancer of its cluster gives it, InsideAddress is what it has inside the cluster, as compose.yml gives it too, and ElsewhereAddress is where the second one is, which nothing has.
const (
	GrafanaAddress   = "192.168.10.53"
	InsideAddress    = "10.43.10.30"
	ElsewhereAddress = "192.168.77.9"
)

// Elsewhere fills the second Grafana, all of whose things have a name that starts with Elsewhere.
func (w *World) Elsewhere() []Request {
	mimir := w.serviceOf("home", "monitoring", "mimir")
	far := &World{}
	logs := far.store("Elsewhere logs", "loki", "http://loki.monitoring.svc.cluster.local:3100", nil)
	metrics := far.store("Elsewhere metrics", "prometheus", "http://"+mimir.ip+":8080/prometheus", nil)
	far.store("Elsewhere sensors", "prometheus", "http://victoria-metrics.data:8428", nil)
	far.board("Elsewhere", "Shop", nil, panel{title: "Lines", store: logs, asks: ask(`{namespace="shop",app="checkout"}`)}, panel{title: "Replicas", store: metrics, asks: ask(`kube_deployment_status_replicas_available{namespace="shop",deployment="checkout"}`)})
	far.rule("Elsewhere", "Shop is down", metrics, ask(`kube_deployment_status_replicas_available{namespace="shop",deployment="web"} == 0`), nil)
	return far.Grafana()
}

// IsElsewhere reports whether something is the second Grafana's.
func IsElsewhere(t Thing) bool {
	return t.Provider == "Grafana" && strings.HasPrefix(t.Name, "Elsewhere")
}

// IsNameless reports whether something is of a cluster that was read without a name.
func IsNameless(t Thing) bool {
	return t.Provider == "Kubernetes" && !strings.HasPrefix(t.Name+"/", "home/") && !strings.HasPrefix(t.Name+"/", "lab/")
}

// Secrets are what the addresses of WithPasswords hold that nobody may read in Marmot.
var Secrets = []string{"made-up-password-7f3a", "made-up-token-51cc"}

// WithPasswords adds two data sources with a secret in their address, and says what each is served by.
func (w *World) WithPasswords() ([]Request, []Link) {
	loki, postgres := w.serviceOf("home", "monitoring", "loki"), w.serviceOf("home", "data", "postgres")
	more := &World{}
	a := more.store("Logs with a password", "loki", "http://reader:"+Secrets[0]+"@"+loki.at("svc")+"/loki?token="+Secrets[1], loki)
	b := more.store("Orders with a password", "grafana-postgresql-datasource", "reader:"+Secrets[0]+"@"+postgres.at("svc"), postgres)
	return more.Grafana(), []Link{{ServedBy, a.Thing, loki.Thing, "the host and the port"}, {ServedBy, b.Thing, postgres.Thing, "the host and the port"}}
}

// AnewOn is the manifest of the Service victoria-metrics on a port, its own when that is 0, and the link that holds while it has its own.
func (w *World) AnewOn(port int) (manifest []byte, link Link) {
	s := w.serviceOf("home", "data", "victoria-metrics")
	if port == 0 {
		port = s.port
	}
	for _, o := range w.clusters[0].objects {
		meta := o["metadata"].(object)
		if o["kind"] == "Service" && meta["name"] == s.name && meta["namespace"] == s.namespace {
			spec := object{}
			for k, v := range o["spec"].(object) {
				spec[k] = v
			}
			spec["ports"] = []object{{"name": "main", "port": port, "targetPort": s.port}}
			manifest = encode(object{"apiVersion": "v1", "kind": "Service", "metadata": meta, "spec": spec})
		}
	}
	return manifest, Link{ServedBy, grafana("DataSource", "Sensors"), s.Thing, "the address http://" + s.at("svc")}
}

// Loki is the Service that the pushed run claims to be, and its address inside the cluster.
func (w *World) Loki() (Thing, string) {
	s := w.serviceOf("home", "monitoring", "loki")
	return s.Thing, s.at("svc.cluster.local")
}

func (w *World) serviceOf(cluster, namespace, name string) *service {
	for _, c := range w.clusters {
		for _, s := range c.services {
			if c.name == cluster && s.namespace == namespace && s.name == name {
				return s
			}
		}
	}
	panic("no Service " + namespace + "/" + name + " in " + cluster)
}

// Crossing are the links between something new and something that isn't.
func Crossing(held []Held, isNew func(Thing) bool) []Held {
	var out []Held
	for _, h := range held {
		if isNew(h.A) != isNew(h.B) {
			out = append(out, h)
		}
	}
	return out
}

// Has reports whether a link is held.
func Has(held []Held, l Link) bool {
	for _, h := range held {
		if h.A == l.A && h.B == l.B || h.A == l.B && h.B == l.A {
			return true
		}
	}
	return false
}

// Lost are the true links that were held before and aren't now.
func (t *Truth) Lost(before, after []Held) []Link {
	var out []Link
	for _, l := range t.Links {
		if Has(before, l) && !Has(after, l) {
			out = append(out, l)
		}
	}
	return out
}

// InBoth are the Services that both clusters have under one namespace and name, as they're called without the cluster.
func (w *World) InBoth() []Thing {
	in := map[string]int{}
	for _, c := range w.clusters {
		for _, s := range c.services {
			in[s.namespace+"/"+s.name]++
		}
	}
	var out []Thing
	for name, n := range in {
		if n > 1 {
			out = append(out, Thing{Provider: "Kubernetes", Type: "Service", Name: name})
		}
	}
	return out
}
