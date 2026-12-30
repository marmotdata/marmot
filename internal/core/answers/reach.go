package answers

import (
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// meaning is what a link says of its two ends when one of them stops. Every link is stored from source to target.
type meaning int

const (
	// unknown is a relation this table lacks. It is not followed, and an answer names it.
	unknown meaning = iota
	// notANeed links two things that go on without one another.
	notANeed
	// targetNeeds is a target that stops with its source.
	targetNeeds
	// sourceNeeds is a source that stops with its target.
	sourceNeeds
	// sourceNeedsAll is a source that stops once all of its targets have.
	sourceNeedsAll
	// contains is a target that is a part of its source: it stops with it, and the source once all its parts have.
	contains
	// installs is a target that its source puts there and takes away. Each goes on when the other only stops.
	installs
	// waits is a target that is installed after its source and runs on without it.
	waits
	// origin is a source that its target is installed from. What runs already goes on without it.
	origin
)

// relation is what one relation means, and where the type of its source makes it mean something else.
type relation struct {
	// moves is set where what the source holds ends up in the target, which is what lineage means in the plain sense.
	moves  bool
	means  meaning
	except []exception
}

// exception is the meaning of a relation for some types of source, from one provider or from any, and for some types of target where that is what tells two uses apart.
type exception struct {
	provider string
	from, to []string
	means    meaning
	// still is set where nothing ends up in the target, though the relation moves data between others
	still bool
}

// workloads are the types that run images.
var workloads = []string{"Container", "CronJob", "DaemonSet", "Deployment", "Pod", "ReplicaSet", "StatefulSet"}

// relations is what the plugins say, read from the lines named beside each entry (plugins/<name>/<name>/ is left out of the path). It decides what is counted and never what somebody may do: relation and type are words a sender chose.
var relations = map[string]relation{
	// The container is the source. postgresql/source.go:258, mysql/source.go:194, mariadb/source.go:197, mssql/source.go:434, snowflake/discover.go:284, bigquery/source.go:279, redshift/discover.go:143, databricks/uc.go:249, clickhouse/source.go:215, mongodb/source.go:274, trino/source.go:236, glue/lineage.go:24, airflow/source.go:263, dagster/source.go:440, grafana/source.go:393, metabase/source.go:298, superset/source.go:446, tableau/discover.go:503, powerbi/assets.go:192, looker/source.go:314, kubernetes/source.go:320, docker/assets.go:361, github/children.go:364
	"CONTAINS": {means: contains},

	// What is read is the source. snowflake/discover.go:806, bigquery/job_lineage.go:137, redshift/lineage.go:73, databricks/lineage.go:244, mssql/source.go:840, airflow/source.go:308, dagster/source.go:583, kafkaconnect/source.go:255, lambda/lineage.go:18, sns/source.go:200, rabbitmq/lineage.go:67, metabase/source.go:409, superset/source.go:481, tableau/discover.go:496, looker/source.go:639, powerbi/assets.go:332, grafana/source.go:397, fivetran/source.go:266, airbyte/assets.go:43
	"FEEDS": {moves: true, means: targetNeeds, except: []exception{
		// Flux and Argo CD install from these. kubernetes/profile_flux.go:639,655,657,661,669
		{provider: "Kubernetes", from: []string{"GitRepository", "OCIRepository", "HelmRepository", "HelmChart", "Bucket", "ExternalArtifact"}, means: origin},
		// argo/argocd.go:250
		{from: []string{"Repository"}, to: []string{"Application"}, means: origin},
	}},

	// The job is the source. snowflake/discover.go:807, databricks/lineage.go:246, mssql/source.go:845, airflow/source.go:334, dagster/source.go:596, kafkaconnect/source.go:259, fivetran/source.go:259, airbyte/assets.go:44, dbtcloud/source.go:408, pubsub/source.go:430, azuredatafactory/assets.go:322, asyncapi/source.go:879
	"PRODUCES": {moves: true, means: targetNeeds},

	// A model and the table it builds. dbt/source.go:909, dbtcloud/artifacts.go:637
	"CREATES": {moves: true, means: targetNeeds},

	// The table is the source and the view the target. mariadb/source.go:845, mssql/source.go:797, databricks/lineage.go:35, unitycatalog/lineage.go:35, trino/view_lineage.go:60, mongodb/source.go:296, cockroachdb/discover.go:754
	"VIEW_OF": {moves: true, means: targetNeeds},

	// What is needed is the source, in most: a table and its view (postgresql/view_lineage.go:74, mysql/view_lineage.go:94, bigquery/view_lineage.go:75, redshift/lineage.go:65, snowflake/discover.go:781), a model and the one built on it (dbt/source.go:900, dbtcloud/artifacts.go:628), a task and the next (airflow/source.go:271, dagster/source.go:462, prefect/source.go:632, snowflake/discover.go:750, jenkins/source.go:433), a source table and its copy (fivetran/source.go:269, airbyte/assets.go:96), an image, network or volume and its container (docker/assets.go:362), storage and the machine on it (proxmox/assets.go:488, truenas/assets.go:323, unraid/assets.go:138), an application and its address (cloudflare/assets.go:173)
	"DEPENDS_ON": {moves: true, means: targetNeeds, except: []exception{
		// The order Flux installs in. kubernetes/profile_flux.go:643,665
		{from: []string{"Kustomization", "HelmRelease"}, means: waits},
		// Drawn from what needs to what is needed. stepfunctions/source.go:209
		{provider: "StepFunctions", from: []string{"StateMachine"}, means: sourceNeeds},
		// azuredatafactory/assets.go:331,337. The one a trigger has to its pipeline, at 279, starts it and runs forward
		{provider: "Azure Data Factory", from: []string{"Pipeline"}, means: sourceNeeds},
		// fabric/assets.go:170
		{provider: "Fabric", from: []string{"Data Pipeline"}, means: sourceNeeds},
		// A step and the job or crawler it runs. gluepipeline/assets.go:255,257,287. From step to step, at 270, it runs forward
		{provider: "Glue", from: []string{"Task"}, to: []string{"Job", "Crawler"}, means: sourceNeeds},
		// A check and what it reads through. vanta/source.go:570
		{provider: "Vanta", from: []string{"Test"}, means: sourceNeeds},
		// A processing activity and the assets it uses. onetrust/discover.go:195
		{provider: "OneTrust", means: sourceNeeds},
		// Who may use what. okta/source.go:667, entraid/source.go:561, googleworkspace/discover.go:514, keycloak/source.go:641
		{from: []string{"Group"}, means: notANeed},
		// A template and what it is applied to, a contract and the table it governs. box/discovery.go:326, datacontract/build.go:173
		{from: []string{"MetadataTemplate", "Classification", "DataContract"}, means: notANeed},
	}},

	// A service and the workloads behind it. kubernetes/source.go:269
	"EXPOSES": {means: sourceNeedsAll},

	// kubernetes/profile_flux.go:626,629,650, argo/argocd.go:262,270,280
	"DEPLOYS": {means: installs},

	// A job and the pipeline it starts, whose tables are then its work. databricks/lineage.go:61
	"RUNS": {moves: true, means: targetNeeds, except: []exception{
		// A workload runs an image, which it gives nothing and which stays without it
		{from: workloads, means: notANeed, still: true},
		{provider: "Kubernetes", from: []string{"Job"}, means: notANeed, still: true},
	}},

	// A schedule or workflow and the workflow it starts. temporal/discover.go:438
	"TRIGGERS": {moves: true, means: targetNeeds},

	// The table with the key is the source, and both can be read without the other. postgresql/source.go:836, mysql/source.go:516, mariadb/source.go:1041, mssql/source.go:729, databricks/lineage.go:45, unitycatalog/lineage.go:50, sqlite/source.go:456
	"FOREIGN_KEY": {means: notANeed},

	// One page or record that names another. outline/workspace.go:243, mediawiki/wiki.go:398, neo4j/discover.go:352
	"REFERENCES": {means: notANeed, except: []exception{
		// An alias answers with what it points at. elasticsearch/source.go:679, opensearch/source.go:610, qdrant/source.go:207, weaviate/source.go:253
		{from: []string{"Alias"}, means: sourceNeedsAll},
	}},

	// Where failed messages go. sqs/source.go:363, lambda/lineage.go:19, rabbitmq/lineage.go:107
	"DLQ": {moves: true, means: notANeed},

	// The channel is the source. asyncapi/source.go:881,883
	"CONSUMES": {moves: true, means: targetNeeds},
	"USES":     {moves: true, means: targetNeeds},

	// What the server calls a link that came without a relation. internal/core/lineage/declare_many.go:270, store.go:118
	"DIRECT":  {moves: true, means: targetNeeds},
	"JOB":     {moves: true, means: targetNeeds},
	"SERVICE": {moves: true, means: targetNeeds},
	"DEFAULT": {moves: true, means: targetNeeds},

	// Links between sources, as internal/core/assetlinks/lineage.go draws them
	"SERVES":      {moves: true, means: targetNeeds},
	"STORES":      {moves: true, means: targetNeeds},
	watchedBy:     {moves: true, means: notANeed},
	"DEPLOYED_AS": {means: origin},
	"BUILT_INTO":  {means: origin},
	"SAME_AS":     {means: notANeed},

	// Who looked at it, which nobody needs it for. internal/core/agent/service.go:16, internal/core/dataquery/consumers.go:19
	agentLookup: {moves: true, means: notANeed},
	dataQuery:   {moves: true, means: notANeed},
}

// leadsTo is what a link between sources has from an address to what is reached at it. It is not followed: the address goes on while one of them does, and nothing sends such links yet.
const leadsTo = "LEADS_TO"

// between are the relations that links between sources have.
var between = []string{"SERVES", "STORES", watchedBy, "DEPLOYED_AS", "BUILT_INTO", leadsTo, "SAME_AS", "RUNS", "REFERENCES"}

const (
	agentLookup = "AGENT_LOOKUP"
	watchedBy   = "WATCHED_BY"
	dataQuery   = "DATA_QUERY"
)

// boards show each part by itself, so one that loses something it reads loses only the parts that read it. The parts are links of their own: grafana/source.go:393,411, superset/source.go:446, metabase/source.go:298, tableau/discover.go:503,514.
var boards = []string{"Dashboard", "Workbook"}

func key(name string) string { return strings.ToUpper(strings.TrimSpace(name)) }

// MovesData reports whether a link is lineage in the plain sense: what the source holds ends up in the target. A relation that isn't known is taken as such.
func MovesData(name, sourceMRN string) bool {
	r, ok := relations[key(name)]
	if !ok || !r.moves {
		return !ok
	}
	m, err := mrn.ParseMRN(sourceMRN)
	if err != nil {
		return true
	}
	source := node{kind: m.Type, providers: []string{m.Provider}}
	return !slices.ContainsFunc(r.except, func(e exception) bool { return e.still && e.holds(source, node{}) })
}

// meaningOf is what a link of a relation means between two things.
func meaningOf(name string, source, target node) meaning {
	r, ok := relations[key(name)]
	if !ok {
		return unknown
	}
	for _, e := range r.except {
		if e.holds(source, target) {
			return e.means
		}
	}
	return r.means
}

func (e exception) holds(source, target node) bool {
	is := func(types []string, n node) bool {
		return types == nil || slices.ContainsFunc(types, func(t string) bool { return strings.EqualFold(t, n.kind) })
	}
	return is(e.from, source) && is(e.to, target) &&
		(e.provider == "" || slices.ContainsFunc(source.providers, func(p string) bool { return strings.EqualFold(p, e.provider) }))
}

// relationsFor lists the relations that can mean one of some things.
func relationsFor(want ...meaning) []string {
	var names []string
	for name, r := range relations {
		if slices.Contains(want, r.means) || slices.ContainsFunc(r.except, func(e exception) bool { return slices.Contains(want, e.means) }) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func knownRelations() []string {
	var names []string
	for name := range relations {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// plainName is what a relation looks like when it is a name and not a text somebody wrote into the field.
var plainName = regexp.MustCompile(`^[A-Z0-9_]{1,40}$`)
