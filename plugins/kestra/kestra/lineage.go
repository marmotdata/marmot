package kestra

import (
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// task is one task of a flow, found anywhere in it: at the top level, inside a flowable task such as Parallel or If, or in the errors, finally and afterExecution branches.
type task struct {
	ID    string
	Type  string
	Props map[string]any
}

// flowTasks walks a flow's task lists in order and returns every task, nested ones included.
func flowTasks(f flow) []task {
	var out []task
	for _, list := range [][]map[string]any{f.Tasks, f.Errors, f.Finally, f.AfterExecution} {
		for _, t := range list {
			collectTasks(t, &out)
		}
	}
	return out
}

// collectTasks records an object with a string id and type as a task, then looks through its properties for nested tasks. A task runner or a condition has a type but no id, so it is not a task.
func collectTasks(v any, out *[]task) {
	switch x := v.(type) {
	case map[string]any:
		id, okID := x["id"].(string)
		typ, okType := x["type"].(string)
		if okID && okType && id != "" && typ != "" {
			*out = append(*out, task{ID: id, Type: typ, Props: x})
		}
		for _, k := range sortedKeys(x) {
			collectTasks(x[k], out)
		}
	case []any:
		for _, e := range x {
			collectTasks(e, out)
		}
	}
}

// flowRef names a flow by namespace and ID.
type flowRef struct {
	Namespace string
	ID        string
}

func (r flowRef) key() string { return r.Namespace + "/" + r.ID }

// templated reports a value Kestra renders at run time, which says nothing certain before the flow runs.
func templated(s string) bool {
	return strings.Contains(s, "{{") || strings.Contains(s, "{%")
}

// literal reads a string property that is set and not a template.
func literal(props map[string]any, key string) (string, bool) {
	s, ok := props[key].(string)
	s = strings.TrimSpace(s)
	if !ok || s == "" || templated(s) {
		return "", false
	}
	return s, true
}

// isSubflowTask reports the task types that start another flow: Subflow, its legacy name Flow, and ForEachItem.
func isSubflowTask(typ string) bool {
	switch shortType(typ) {
	case "Subflow", "ForEachItem":
		return true
	case "Flow":
		// io.kestra.plugin.core.trigger.Flow is a trigger, not a task.
		return !strings.Contains(typ, ".trigger.")
	}
	return false
}

func shortType(typ string) string {
	return typ[strings.LastIndex(typ, ".")+1:]
}

// subflowCalls returns the flows a flow's tasks start, in task order, without repeats. A call whose namespace or flow ID is a template is skipped.
func subflowCalls(tasks []task) []flowRef {
	var out []flowRef
	seen := map[string]bool{}
	for _, t := range tasks {
		if !isSubflowTask(t.Type) {
			continue
		}
		ns, ok1 := literal(t.Props, "namespace")
		id, ok2 := literal(t.Props, "flowId")
		if !ok1 || !ok2 {
			continue
		}
		r := flowRef{Namespace: ns, ID: id}
		if !seen[r.key()] {
			seen[r.key()] = true
			out = append(out, r)
		}
	}
	return out
}

// upstreamFlows returns the flows whose executions start this one through a Flow trigger: dependsOn (Kestra 2), preconditions.flows (Kestra 1) and ExecutionFlowCondition conditions. A dependency on a whole namespace names no flow and is skipped.
func upstreamFlows(f flow) []flowRef {
	var out []flowRef
	seen := map[string]bool{}
	add := func(m map[string]any) {
		ns, ok1 := literal(m, "namespace")
		id, ok2 := literal(m, "flowId")
		if !ok1 || !ok2 {
			return
		}
		r := flowRef{Namespace: ns, ID: id}
		if !seen[r.key()] {
			seen[r.key()] = true
			out = append(out, r)
		}
	}
	for _, trig := range f.Triggers {
		typ, _ := trig["type"].(string)
		// io.kestra.plugin.core.trigger.Flow, or io.kestra.core.models.triggers.types.Flow before Kestra 0.17.
		if shortType(typ) != "Flow" {
			continue
		}
		for _, d := range objects(trig["dependsOn"]) {
			add(d)
		}
		if pre, ok := trig["preconditions"].(map[string]any); ok {
			for _, d := range objects(pre["flows"]) {
				add(d)
			}
		}
		for _, c := range objects(trig["conditions"]) {
			if ct, _ := c["type"].(string); strings.HasSuffix(ct, "ExecutionFlowCondition") {
				add(c)
			}
		}
	}
	return out
}

func objects(v any) []map[string]any {
	list, _ := v.([]any)
	var out []map[string]any
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// dataRef is a dataset a task reads or writes, named the way the dataset's own Marmot plugin names it.
type dataRef struct {
	MRN   string
	Write bool
}

// dataTask says how a task type names the one dataset it reads or writes. Only types whose dataset is an explicit property are listed: a SQL statement is never parsed.
type dataTask struct {
	write   bool
	resolve func(props map[string]any) (string, bool)
}

// dataTasks maps a task type to how its dataset is named. Kestra plugin defaults declared in the flow fill properties a task leaves out.
var dataTasks = map[string]dataTask{
	"io.kestra.plugin.jdbc.postgresql.Batch":   {write: true, resolve: postgresTable},
	"io.kestra.plugin.jdbc.postgresql.CopyIn":  {write: true, resolve: postgresTable},
	"io.kestra.plugin.jdbc.postgresql.CopyOut": {write: false, resolve: postgresTable},
	"io.kestra.plugin.jdbc.mysql.Batch":        {write: true, resolve: mysqlTable},
	"io.kestra.plugin.aws.s3.Upload":           {write: true, resolve: s3Bucket},
	"io.kestra.plugin.aws.s3.Download":         {write: false, resolve: s3Bucket},
	"io.kestra.plugin.aws.s3.Downloads":        {write: false, resolve: s3Bucket},
}

// dataLineage returns the datasets a flow's tasks read and write, without repeats, in task order.
func dataLineage(f flow, tasks []task) []dataRef {
	var out []dataRef
	seen := map[string]bool{}
	for _, t := range tasks {
		dt, ok := dataTasks[t.Type]
		if !ok {
			continue
		}
		props := withDefaults(f, t)
		m, ok := dt.resolve(props)
		if !ok {
			continue
		}
		key := m
		if dt.write {
			key += "|w"
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, dataRef{MRN: m, Write: dt.write})
		}
	}
	return out
}

// withDefaults is a task's properties with the flow's plugin defaults for its type filled in where the task sets nothing. Defaults declared on a namespace or the server are not visible through the API.
func withDefaults(f flow, t task) map[string]any {
	if len(f.PluginDefaults) == 0 {
		return t.Props
	}
	props := map[string]any{}
	for _, d := range f.PluginDefaults {
		typ, _ := d["type"].(string)
		values, _ := d["values"].(map[string]any)
		if typ == "" || values == nil || !(t.Type == typ || strings.HasPrefix(t.Type, typ+".")) {
			continue
		}
		for k, v := range values {
			if _, set := props[k]; !set {
				props[k] = v
			}
		}
	}
	for k, v := range t.Props {
		props[k] = v
	}
	return props
}

// jdbcURL parses jdbc:<driver>://host[:port]/database[?params] into a lowercase host:port and the database.
func jdbcURL(raw, driver string, defaultPort int) (hostPort, database string, ok bool) {
	rest, found := strings.CutPrefix(raw, "jdbc:"+driver+"://")
	if !found {
		return "", "", false
	}
	u, err := url.Parse("x://" + rest)
	if err != nil || u.Hostname() == "" || strings.Contains(u.Host, ",") {
		return "", "", false
	}
	database = strings.Trim(u.Path, "/")
	if database == "" || strings.Contains(database, "/") {
		return "", "", false
	}
	port := u.Port()
	if port == "" {
		port = strconv.Itoa(defaultPort)
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port), database, true
}

// postgresTable names the table a PostgreSQL task reads or writes: database from the JDBC URL, schema from the table name or public, the schema of PostgreSQL's default search path.
func postgresTable(props map[string]any) (string, bool) {
	raw, ok := literal(props, "url")
	if !ok {
		return "", false
	}
	host, db, ok := jdbcURL(raw, "postgresql", 5432)
	if !ok {
		return "", false
	}
	table, ok := literal(props, "table")
	if !ok {
		return "", false
	}
	// A quoted identifier may hold a dot, so it is not split: such a table yields no lineage.
	if strings.Contains(table, `"`) {
		return "", false
	}
	parts := strings.Split(table, ".")
	switch len(parts) {
	case 1:
		parts = []string{"public", parts[0]}
	case 2:
	default:
		return "", false
	}
	return mrn.Asset("Table", "PostgreSQL", db, parts[0], parts[1]).WithHost(host).String(), true
}

// mysqlTable names the table a MySQL task writes: the database from the table name, else from the JDBC URL.
func mysqlTable(props map[string]any) (string, bool) {
	raw, ok := literal(props, "url")
	if !ok {
		return "", false
	}
	host, db, ok := jdbcURL(raw, "mysql", 3306)
	if !ok {
		return "", false
	}
	table, ok := literal(props, "table")
	if !ok {
		return "", false
	}
	if strings.Contains(table, "`") {
		return "", false
	}
	parts := strings.Split(table, ".")
	switch len(parts) {
	case 1:
		parts = []string{db, parts[0]}
	case 2:
	default:
		return "", false
	}
	return mrn.Asset("Table", "MySQL", parts[0], parts[1]).WithHost(host).String(), true
}

// s3Bucket names the bucket an S3 task reads or writes. A custom endpoint, such as MinIO, becomes a host hint.
func s3Bucket(props map[string]any) (string, bool) {
	bucket, ok := literal(props, "bucket")
	if !ok {
		return "", false
	}
	m := mrn.Asset("Bucket", "S3", bucket)
	if _, set := props["endpointOverride"]; set {
		endpoint, ok := literal(props, "endpointOverride")
		if !ok {
			return "", false
		}
		u, err := url.Parse(endpoint)
		if err != nil || u.Hostname() == "" {
			return "", false
		}
		port := u.Port()
		if port == "" {
			port = "443"
			if u.Scheme == "http" {
				port = "80"
			}
		}
		m = m.WithHost(net.JoinHostPort(strings.ToLower(u.Hostname()), port))
	}
	return m.String(), true
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
