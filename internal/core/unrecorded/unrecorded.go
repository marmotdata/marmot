// Package unrecorded says what plugins leave out, so that nothing found is told as not known.
package unrecorded

import (
	"slices"
	"strings"
)

// What people ask of a thing that its source doesn't tell Marmot. Nothing found is then not known, and not none.
const (
	// WatchedBy are the dashboards and alerts that watch a thing. Marmot knows those whose queries name it exactly, and not those that find it by a pattern or a variable.
	WatchedBy = "watched_by"
	// ReachedAt are the hostnames and routes that lead to it.
	ReachedAt = "reached_at"
	// CalledBy are the apps that call it.
	CalledBy = "called_by"
	// UsedBy are the jobs, apps and dashboards that read or write it. Marmot knows those that another source names.
	UsedBy = "used_by"
	// DeployedTo is what is built or deployed from it.
	DeployedTo = "deployed_to"
)

// left says what the plugins leave out, by provider and type, without types for all a provider has. An entry goes once a plugin sends it: TestWhatPluginsLeaveOut reads their code.
var left = []struct {
	providers, types, what []string
}{
	{[]string{"Kubernetes"}, []string{"Cluster", "Namespace", "Service", "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "Pod"}, []string{WatchedBy, ReachedAt, CalledBy}},
	{[]string{"Kubernetes"}, []string{"CronJob", "Job"}, []string{WatchedBy}},
	{[]string{"Docker", "Proxmox", "TrueNAS", "Unraid"}, []string{"App", "Compose Project", "Container", "Host", "LXC Container", "Node", "Server", "System", "Virtual Machine"}, []string{WatchedBy, ReachedAt, CalledBy}},
	{[]string{"Tailscale"}, []string{"Device", "Host", "Node"}, []string{WatchedBy, CalledBy}},
	{[]string{"Cloud Run"}, []string{"Service"}, []string{WatchedBy, CalledBy}},
	{[]string{"Lambda"}, nil, []string{WatchedBy, CalledBy}},
	{[]string{"GitHub", "GitLab", "Gitea"}, []string{"Repository"}, []string{DeployedTo}},
	{stores, nil, []string{UsedBy}},
}

// stores are the providers whose plugins say what a store holds, what its views read and its keys, and not who reads or writes it.
var stores = []string{
	"AzureBlob", "Bigtable", "Cassandra", "ClickHouse", "CockroachDB", "Couchbase", "Delta Lake", "Doris", "DuckDB", "DynamoDB", "Elasticsearch", "Firebase", "GCS", "Hive", "Iceberg", "Kafka", "Kinesis", "MariaDB", "MongoDB", "MySQL", "NATS", "Neo4j", "OpenSearch",
	"Oracle", "PostgreSQL", "Presto", "Qdrant", "QuestDB", "Redis", "S3", "SQLite", "SQS", "StarRocks", "Trino", "Weaviate",
}

// Of lists what Marmot doesn't learn of things of a type from their source.
func Of(providers []string, kind string) []string {
	is := func(names []string, name string) bool {
		return slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) })
	}
	for _, u := range left {
		if (u.types == nil || is(u.types, kind)) && slices.ContainsFunc(providers, func(p string) bool { return is(u.providers, p) }) {
			return slices.Clone(u.what)
		}
	}
	return nil
}
