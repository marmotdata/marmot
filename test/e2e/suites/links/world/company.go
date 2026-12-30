package world

import (
	"fmt"
	"slices"
)

// New is the made company. Every name, address and image is made up.
func New() *World {
	w := &World{}
	w.Truth.Kinds, w.Truth.Later = kinds, laters
	home, lab := w.cluster("home"), w.cluster("lab")

	for _, ns := range []string{"monitoring", "logging-old", "media", "media-tools", "games", "data", "home-automation", "flux-system", "backups", "photos", "mail"} {
		w.namespace(home, ns, nil)
	}
	w.namespace(home, "shop", object{"team": "payments"})
	for _, ns := range []string{"monitoring", "media", "games", "bench"} {
		w.namespace(lab, ns, nil)
	}

	for _, c := range w.clusters {
		w.allow(Contains, kube(c, "Namespace", "default"), kube(c, "Service", "default", "kubernetes"), "every cluster has its own API there")
	}

	ops := w.repository(home, "home-ops", "https://github.com/acme/home-ops")
	deploy := w.repository(home, "shop-deploy", "ssh://git@git.corp.example/acme/shop-deploy.git")
	platform := w.kustomization(home, ops, "monitoring", "./infrastructure/monitoring")
	databases := w.kustomization(home, ops, "data", "./infrastructure/data")
	media := w.kustomization(home, ops, "media", "./apps/media")
	games := w.kustomization(home, ops, "games", "./apps/games")
	automation := w.kustomization(home, ops, "home-automation", "./apps/home-automation")
	shop := w.kustomization(home, deploy, "shop", "./deploy/production")

	// Monitoring
	grafanaSvc := w.service(w.workload(home, "Deployment", "monitoring", "grafana", "docker.io/grafana/grafana:13.4.0", platform, nil), 3000, 3000, InsideAddress, platform)
	w.loadBalancer(grafanaSvc, home, GrafanaAddress)
	loki := w.stateful(home, "monitoring", "loki", "docker.io/grafana/loki:3.6.2", 3100, "", platform)
	gateway := w.service(w.workload(home, "Deployment", "monitoring", "loki-gateway", "docker.io/nginxinc/nginx-unprivileged:1.29", platform, nil), 80, 8080, "", platform)
	mimir := w.stateful(home, "monitoring", "mimir", "docker.io/grafana/mimir:3.0.1", 8080, "10.43.10.20", platform)
	alertmanager := w.stateful(home, "monitoring", "alertmanager", "quay.io/prometheus/alertmanager:v0.30.0", 9093, "", platform)
	tempo := w.stateful(home, "monitoring", "tempo", "docker.io/grafana/tempo:2.10.0", 3200, "", platform)
	prometheus := w.stateful(home, "monitoring", "prometheus", "quay.io/prometheus/prometheus:v3.8.0", 9090, "", platform)
	thanos := w.app(home, "monitoring", "thanos-query", "quay.io/thanos/thanos:v0.40.1", 10902, platform, nil)
	oldLoki := w.stateful(home, "logging-old", "loki", "docker.io/grafana/loki:2.9.8", 3100, "", nil)

	// Apps
	jellyfin := w.app(home, "media", "jellyfin", "ghcr.io/jellyfin/jellyfin:10.11.4", 8096, media, nil)
	w.app(home, "media", "sonarr", "ghcr.io/home-operations/sonarr:4.0.16", 8989, media, nil)
	w.app(home, "media", "thumbnailer", "registry.corp.example/acme/thumbnailer:2.4.0", 8090, media, nil)
	w.app(home, "photos", "thumbnailer", "registry.corp.example/acme/thumbnailer:2.4.0", 8090, nil, nil)
	w.app(home, "photos", "gallery", "registry.corp.example/acme/gallery:5.1.0", 2342, nil, nil)
	minecraft := w.stateful(home, "games", "minecraft", "docker.io/itzg/minecraft-server:2026.11.0", 25565, "", games)
	lobby := w.app(home, "games", "lobby", "registry.corp.example/acme/lobby:1.0.3", 8080, games, nil)
	hass := w.app(home, "home-automation", "home-assistant", "ghcr.io/home-assistant/home-assistant:2026.12.1", 8123, automation, nil)
	w.app(home, "mail", "relay", "registry.corp.example/acme/relay:0.9.0", 25, nil, nil)
	w.cronJob(home, "backups", "nightly", "docker.io/restic/restic:0.18.1")
	team := object{"team": "payments"}
	web := w.app(home, "shop", "web", "registry.corp.example/acme/shop-web:8.2.0", 80, shop, team)
	checkout := w.app(home, "shop", "checkout", "registry.corp.example/acme/checkout:3.3.1", 8080, shop, team)
	cart := w.app(home, "shop", "cart", "registry.corp.example/acme/cart:3.1.0", 8080, shop, team)

	// Data
	postgres := w.stateful(home, "data", "postgres", "docker.io/library/postgres:19.0", 5432, "", databases)
	mysql := w.stateful(home, "data", "mysql", "docker.io/library/mysql:9.5", 3306, "", databases)
	search := w.stateful(home, "data", "elasticsearch", "docker.elastic.co/elasticsearch/elasticsearch:9.3.0", 9200, "", databases)
	victoria := w.stateful(home, "data", "victoria-metrics", "docker.io/victoriametrics/victoria-metrics:v1.131.0", 8428, "", databases)
	warehouse := w.externalName(home, "data", "warehouse", "db.corp.example")

	// The second cluster repeats names of the first, and its Services have addresses from the same range
	labLoki := w.stateful(lab, "monitoring", "loki", "docker.io/grafana/loki:3.6.2", 3100, "", nil)
	labMimir := w.stateful(lab, "monitoring", "mimir", "docker.io/grafana/mimir:3.0.1", 8080, "10.43.10.21", nil)
	labJellyfin := w.app(lab, "media", "jellyfin", "ghcr.io/jellyfin/jellyfin:10.11.4", 8096, nil, nil)
	w.service(w.workload(lab, "Deployment", "bench", "runner", "registry.corp.example/acme/bench-runner:0.3.0", nil, nil), 8080, 8080, "10.43.10.20", nil)

	// Two Services whose names read the same once the parts are joined: media-tools/loki and media/tools-loki
	toolsLoki := w.app(home, "media-tools", "loki", "docker.io/grafana/loki:3.6.2", 3100, nil, nil)
	loadedLoki := w.app(home, "media", "tools-loki", "docker.io/grafana/loki:3.6.2", 3100, nil, nil)

	// Names on the internet
	w.route(home, "Ingress", "media", "jellyfin", "tv.example.org", "jellyfin", 8096, jellyfin)
	w.route(home, "Ingress", "shop", "web", "shop.example.org", "web", 80, web)
	w.route(home, "Ingress", "monitoring", "grafana", "grafana.example.org", "grafana", 3000, grafanaSvc)
	w.route(home, "Ingress", "home-automation", "home-assistant", "ha.example.org", "home-assistant", 8123, hass)
	w.route(home, "HTTPRoute", "games", "lobby", "play.example.org", "lobby", 8080, lobby)
	w.loadBalancer(minecraft, home, "203.0.113.25")
	gone := w.route(home, "Ingress", "photos", "legacy", "old.example.org", "sonarr", 8989, nil)
	w.Truth.Traps = append(w.Truth.Traps, Trap{"a route to a Service that isn't there", gone, "photos/sonarr:8989", []Thing{kube(home, "Service", "media", "sonarr")}, "an Ingress only reaches Services of its own namespace, and that Service is in another"})

	// Data sources that a Service serves, each address written another way
	logs := w.store("Logs", "loki", "http://"+loki.at("svc.cluster.local"), loki)
	metrics := w.store("Metrics", "prometheus", fmt.Sprintf("http://%s:%d/prometheus", mimir.ip, mimir.port), mimir)
	w.store("Alerts", "alertmanager", "http://"+alertmanager.at("svc"), alertmanager)
	w.store("Traces", "tempo", "http://"+tempo.at(""), tempo)
	scrapes := w.store("Prometheus", "prometheus", "HTTP://Prometheus.Monitoring.SVC.Cluster.Local:9090/", prometheus)
	w.store("Gateway logs", "loki", "http://"+gateway.host("svc"), gateway)
	w.store("Shop orders", "grafana-postgresql-datasource", postgres.at("svc.cluster.local"), postgres)
	w.store("Mail archive", "mysql", mysql.at("svc"), mysql)
	w.store("Search", "elasticsearch", "http://"+search.at("svc.cluster.local"), search)
	// It holds what both clusters send, so only a query that names the cluster is about one of them
	long := w.store("Long term", "prometheus", "http://"+thanos.at("svc.cluster.local"), thanos)
	sensors := w.store("Sensors", "prometheus", "http://"+victoria.at("svc"), victoria)
	oldLogs := w.store("Old logs", "loki", "http://"+oldLoki.at("svc"), oldLoki)

	// Data sources that only look like it
	lokis := []Thing{loki.Thing, oldLoki.Thing, labLoki.Thing, toolsLoki.Thing}
	short := w.falseStore("a name without its namespace", "Loki by short name", "loki", "http://loki:3100", "three namespaces have a Service of that name, and only where Grafana runs says which", oldLoki.Thing, labLoki.Thing, toolsLoki.Thing)
	w.allow(ServedBy, short.Thing, loki.Thing, "Grafana runs in monitoring, where the short name means this one")
	w.falseStore("a port that does not match", "Loki on another port", "loki", "http://loki.monitoring.svc:3199", "the Service has no such port", lokis...)
	w.falseStore("the container's port", "Gateway by container port", "loki", "http://loki-gateway.monitoring.svc:8080", "8080 is the port of the container, and the Service listens on 80", gateway.Thing)
	w.falseStore("an ExternalName by its name", "Warehouse", "grafana-postgresql-datasource", "warehouse.data.svc:5432", "the Service is another name for db.corp.example and serves nothing", warehouse.Thing, postgres.Thing)
	corporate := w.falseStore("where an ExternalName points", "Corporate database", "grafana-postgresql-datasource", "db.corp.example:5432", "it's outside both clusters, and the Service only points there too", warehouse.Thing, postgres.Thing)
	w.falseStore("an address of the other cluster", Stray, "prometheus", "http://10.43.10.21:8080", "Grafana is in home, where no Service has it, and lab gives it to another", labMimir.Thing, mimir.Thing)
	labMetrics := w.falseStore("a store outside both clusters", "Lab metrics", "prometheus", "https://metrics.lab.example.org", "no Service or route answers to it", labMimir.Thing, mimir.Thing)
	w.falseStore("a namespace that is gone", "Retired logs", "loki", "http://loki.retired.svc:3100", "home has no such namespace", lokis...)
	w.falseStore("this very machine", "Sidecar", "prometheus", "http://localhost:9090", "localhost is Grafana's own", prometheus.Thing)
	tools := w.falseStore("two names that read the same when joined", "Tools logs", "loki", "http://loki.media-tools.svc:3100", "media-tools/loki isn't media/tools-loki", loadedLoki.Thing)
	w.allow(ServedBy, tools.Thing, toolsLoki.Thing, "the address http://loki.media-tools.svc:3100")
	w.allow(ServedBy, tools.Thing, toolsLoki.runs.Thing, "through the Service")
	w.Truth.Outside = append(w.Truth.Outside, Pointer{corporate.Thing, corporate.url}, Pointer{labMetrics.Thing, labMetrics.url})

	// Dashboards
	const up, lines = "kube_deployment_status_replicas_available{%s}", "{%s}"
	ns := func(c *cluster, name string) Thing { return kube(c, "Namespace", name) }
	w.board("Apps", "Film nights", nil, panel{title: "Replicas", store: metrics, asks: ask(up, of(jellyfin))}, panel{title: "Log lines", store: logs, asks: ask(lines, logsOf(jellyfin))})
	shopBoard := w.board("Apps", "Order desk", nil, panel{title: "Till replicas", store: metrics, asks: ask(up, of(checkout))}, panel{title: "Basket replicas", store: metrics, asks: ask(up, of(cart))}, panel{title: "Till log lines", store: logs, asks: ask(lines, logsOf(checkout))})
	w.board("Apps", "Front page", nil, panel{title: "Page replicas", store: metrics, asks: ask(up, of(web))})
	gamesBoard := w.board("Apps", "Game night", nil, panel{title: "Minecraft ready", store: metrics, asks: ask("kube_statefulset_status_replicas_ready{%s}", of(minecraft))})
	houseBoard := w.board("Apps", "House keeping", nil, panel{title: "Replicas", store: metrics, asks: ask(up, of(hass))})
	w.board("Apps", "Picture frames", nil, panel{title: "Memory", store: metrics, asks: ask("sum by (pod) (container_memory_working_set_bytes{%s})", in(home, "photos"))})
	climate := w.board("House", "Climate", nil, panel{title: "Temperature", store: sensors, asks: ask("avg by (room) (room_temperature_celsius)")})
	w.board("House", "Energy", nil, panel{title: "Power", store: sensors, asks: ask("sum(meter_power_watts)")})
	loggingBoard := w.board("Cluster", "Log stores", nil, panel{title: "Loki ready", store: metrics, asks: ask("kube_statefulset_status_replicas_ready{%s}", of(loki))}, panel{title: "Lines from the old Loki", store: oldLogs, asks: ask("sum(rate({%s}[5m]))", in(home, "logging-old"))})
	dataBoard := w.board("Cluster", "Storage engines", nil, panel{title: "Postgres ready", store: metrics, asks: ask("kube_statefulset_status_replicas_ready{%s}", of(postgres))}, panel{title: "Disk used", store: metrics, asks: ask("sum(kubelet_volume_stats_used_bytes{%s})", in(home, "data"))})
	backupBoard := w.board("Cluster", "Nightly copies", nil, panel{title: "Failed jobs", store: metrics, asks: ask("sum(kube_job_status_failed{%s})", in(home, "backups"))})
	nodes := w.board("Cluster", "Machine room", nil, panel{title: "Load", store: metrics, asks: ask("avg by (instance) (node_load5)")})
	choice := object{"name": "namespace", "type": "custom", "query": "media,games,shop", "current": object{"text": "media", "value": "media"}, "options": []object{{"text": "media", "value": "media", "selected": true}, {"text": "games", "value": "games"}, {"text": "shop", "value": "shop"}}}
	w.board("Cluster", "Namespace picker", []object{choice}, panel{title: "Restarts", store: metrics, asks: falseAsk("a variable", `sum(rate(kube_pod_container_status_restarts_total{namespace="$namespace"}[5m]))`, "whoever looks picks the namespace, and media is only what was picked last", []Thing{ns(home, "media")})})
	w.board("Cluster", "Fun and films", nil, panel{title: "Processor time", store: metrics, asks: falseAsk("a regular expression in a dashboard", `sum(rate(container_cpu_usage_seconds_total{namespace=~"media|games"}[5m]))`, "a pattern is no exact name", []Thing{ns(home, "media"), ns(home, "games")})})
	w.board("Cluster", "How to write queries", nil, panel{title: "Read me", text: "Copy this and change the namespace: `up{namespace=\"mail\"}`"})
	w.Truth.Traps = append(w.Truth.Traps, Trap{"a query in a text panel", grafana("Dashboard", "Cluster", "How to write queries"), `up{namespace="mail"}`, []Thing{ns(home, "mail")}, "it's an example in prose, and nothing runs it"})
	w.board("Cluster", "Films for years", nil, panel{title: "Replicas", store: long, asks: falseAsk("a store that holds several clusters", up2(jellyfin), "another query on this store names a cluster, so it holds more than one, and this one says neither", []Thing{jellyfin.Thing, ns(home, "media")})})
	w.board("Cluster", "Disks for years", nil, panel{title: "Disk used", store: long, asks: ask("sum(kubelet_volume_stats_used_bytes{%s})", named{`cluster="home",namespace="data"`, ns(home, "data"), nil})})
	cluster := object{"name": "cluster", "type": "query", "datasource": object{"type": metrics.kind, "uid": metrics.uid}, "query": object{"query": "label_values(up, cluster)", "refId": "A"}, "definition": "label_values(up, cluster)", "refresh": 2, "hide": 2, "current": object{}}
	w.board("Cluster", "Stock overview", []object{cluster}, panel{title: "Replicas", store: metrics, asks: falseAsk("a cluster that is a variable", `sum(kube_deployment_status_replicas_available{cluster="$cluster",namespace="mail"})`, "only what is picked says which cluster it means, as on the dashboards that come with Prometheus", []Thing{ns(home, "mail")})}, panel{title: "Disk used", store: metrics, asks: ask("sum(kubelet_volume_stats_used_bytes{%s})", in(home, "photos"))})
	w.board("Lab", "Lab overview", nil, panel{title: "Jellyfin in the lab", store: labMetrics, asks: falseAsk("a name in the other cluster's store", up2(jellyfin), "the store is the lab's, so it's the lab's jellyfin", []Thing{jellyfin.Thing, ns(home, "media")}, labJellyfin.Thing, ns(lab, "media"))})

	// Alert rules
	w.rule("Apps", "Jellyfin is down", metrics, ask(up+" == 0", of(jellyfin)), nil)
	w.rule("Apps", "Media disk is filling up", metrics, ask("kubelet_volume_stats_available_bytes{%s} < 1e10", in(home, "media")), nil)
	w.rule("Apps", "Too many failed payments", logs, ask(`sum(count_over_time({%s} |= "level=error" [5m])) > 5`, logsOf(checkout)), shopBoard)
	w.rule("Apps", "Baskets are slow", metrics, ask("histogram_quantile(0.99, sum by (le) (rate(http_request_duration_seconds_bucket{%s}[5m]))) > 1", of(cart)), shopBoard)
	w.rule("Apps", "Minecraft is down", metrics, ask("kube_statefulset_status_replicas_ready{%s} == 0", of(minecraft)), gamesBoard)
	w.rule("Apps", "Heating may be off", metrics, ask(up+" == 0", of(hass)), houseBoard)
	w.rule("House", "Freezer is warm", sensors, ask(`max(room_temperature_celsius{room="freezer"}) > -12`), climate)
	w.rule("Cluster", "Loki is down", metrics, ask("kube_statefulset_status_replicas_ready{%s} == 0", of(loki)), loggingBoard)
	w.rule("Cluster", "Old Loki still gets lines", oldLogs, ask("sum(rate({%s}[1h])) > 0", in(home, "logging-old")), loggingBoard)
	w.rule("Cluster", "Database disk is filling up", metrics, ask("kubelet_volume_stats_available_bytes{%s} < 1e10", in(home, "data")), dataBoard)
	w.rule("Cluster", "Backup failed", metrics, ask("kube_job_status_failed{%s} > 0", in(home, "backups")), backupBoard)
	w.rule("Cluster", "Fun is restarting", metrics, ask("sum(increase(kube_pod_container_status_restarts_total{%s}[1h])) > 3 or sum(increase(kube_pod_container_status_restarts_total{%s}[1h])) > 3", in(home, "media"), in(home, "games")), nil)
	w.rule("Cluster", "Pod keeps restarting", metrics, everywhere("increase(kube_pod_container_status_restarts_total[1h]) > 5"), nil)
	w.rule("Cluster", "Volume is almost full", metrics, everywhere("kubelet_volume_stats_available_bytes / kubelet_volume_stats_capacity_bytes < 0.05"), nodes)
	w.rule("Cluster", "Deployment stands still", scrapes, everywhere("kube_deployment_status_replicas_available == 0"), nil)

	// Alert rules that only look as if they watch something
	w.rule("Cluster", "Films or games use a lot of memory", metrics, falseAsk("a regular expression", `sum(container_memory_working_set_bytes{namespace=~"media|games"}) > 3e10`, "a pattern is no exact name", []Thing{ns(home, "media"), ns(home, "games")}), nil)
	w.rule("Cluster", "Pods wait outside production", metrics, falseAsk("a negative matcher", `sum(kube_pod_status_phase{phase="Pending",namespace!="shop"}) > 10`, "it watches everything but the shop", []Thing{ns(home, "shop")}), nil)
	w.rule("Cluster", "Lobby has too few replicas", scrapes, falseAsk("a label renamed on the way", `kube_deployment_spec_replicas{namespace="monitoring",exported_namespace="games",deployment="lobby"} < 1`, "namespace is where the exporter runs, and the workload's own was renamed to exported_namespace", []Thing{ns(home, "monitoring")}, lobby.runs.Thing, ns(home, "games")), nil)
	w.rule("Cluster", "Node exporter is gone", scrapes, falseAsk("a label written by the query", `absent(label_replace(up{job="node"}, "namespace", "shop", "", "")) == 1`, "the query writes the label itself", []Thing{ns(home, "shop")}), nil)
	w.rule("House", "Shop window lights are off", sensors, falseAsk("a name in the title", `light_on{room="porch"} == 0`, "the title isn't the query", []Thing{ns(home, "shop")}), nil)
	w.rule("Lab", "Lab games are down", long, falseAsk("the other cluster by its label", `kube_statefulset_status_replicas_ready{cluster="lab",namespace="games"} == 0`, "the cluster label says it's the lab's", []Thing{ns(home, "games")}, ns(lab, "games")), nil)
	w.rule("Lab", "Lab disk is filling up", labMetrics, falseAsk("a rule on the other cluster's store", `kubelet_volume_stats_available_bytes{namespace="media"} < 1e10`, "the store is the lab's", []Thing{ns(home, "media")}, ns(lab, "media")), nil)
	w.rule("Cluster", "Games stop in some cluster", long, falseAsk("a rule on a store that holds several clusters", `kube_statefulset_status_replicas_ready{namespace="games",statefulset="minecraft"} == 0`, "the store holds more than one cluster, and the rule says neither", []Thing{minecraft.runs.Thing, ns(home, "games")}), nil)
	w.rule("Cluster", "A Loki stands still", metrics, falseAsk("a workload without its namespace", `kube_statefulset_status_replicas_ready{statefulset="loki"} == 0`, "two namespaces have one", []Thing{loki.runs.Thing, oldLoki.runs.Thing}), nil)
	w.rule("Cluster", "Retired jobs run again", metrics, falseAsk("a namespace that is gone", `kube_job_status_active{namespace="retired"} > 0`, "home has no such namespace", nil), nil)
	w.rule("Cluster", "Mail in the wrong case", metrics, falseAsk("another case", `kube_pod_status_ready{namespace="Mail"} == 0`, "names in Kubernetes are lower case, so it matches nothing", []Thing{ns(home, "mail")}), nil)
	w.rule("Cluster", "Database log names the shop", logs, ask(`count_over_time({%s} |= "namespace=\"shop\"" [5m]) > 0`, in(home, "data")).with(falseAsk("a name in a line filter", `|= "namespace=\"shop\""`, "it's text that is looked for in the lines", []Thing{ns(home, "shop")})), nil)
	w.rule("Cluster", "Interface answers slowly", scrapes, falseAsk("a name in a comment", "probe_duration_seconds{job=\"api\"} > 2 # was namespace=\"shop\" once", "it's a comment", []Thing{ns(home, "shop")}), nil)

	w.Truth.settle()
	named := map[Thing]bool{}
	for _, l := range slices.Concat(w.Truth.Links, w.Truth.Allowed) {
		if l.Kind != WatchedRule {
			continue
		}
		named[l.B] = true
	}
	for _, name := range home.namespaces {
		if !named[ns(home, name)] {
			w.Truth.Unnamed = append(w.Truth.Unnamed, ns(home, name))
		}
	}
	w.Truth.Questions = w.questions()
	return w
}

// up2 is the replicas of a Service's workload, by its namespace and name.
func up2(s *service) string {
	return "kube_deployment_status_replicas_available{" + of(s).matchers + "}"
}
