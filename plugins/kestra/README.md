The Kestra plugin reads the Kestra REST API and catalogues each namespace that holds flows and each flow as a Pipeline. It links them into lineage:

- Namespace CONTAINS Pipeline, for each flow in the namespace.
- Pipeline DEPENDS_ON Pipeline, from a flow to each flow it starts with a `Subflow` or `ForEachItem` task, and from a flow to each flow whose `Flow` trigger waits on it.
- Table FEEDS Pipeline and Pipeline PRODUCES Table, for tasks that name their table or bucket outright (see [Data lineage](#data-lineage)).

The plugin works with Kestra 1.0 and later, open-source or Enterprise. Deleted flows are left out. Disabled flows are catalogued with `disabled` set.

## MRNs

| Asset | MRN |
|---|---|
| Namespace | `mrn://asset/namespace/kestra/<namespace>` |
| Flow | `mrn://asset/pipeline/kestra/"<namespace>".<flow-id>` |

A namespace holds dots, so in a flow's MRN it is quoted as one level, as in `"company.team".orders`.

Each flow carries its namespace, ID, revision, whether it is disabled, its labels, its declared inputs with their types, the IDs and types of its tasks (nested ones included), its trigger IDs, the cron expressions of its enabled schedules and a link to it in the Kestra UI. Executions change from one run to the next, so the plugin keeps them out of the catalog: the tools read them instead.

## Data lineage

Lineage comes from the flow definition, never from running it. Only task types whose dataset is an explicit property are read, and a property that holds a template such as `{{ secret('PG_URL') }}` gives no lineage. SQL in a `Query` or `Queries` task is never parsed.

| Task type | Lineage |
|---|---|
| `io.kestra.plugin.jdbc.postgresql.Batch`, `CopyIn` | Pipeline PRODUCES the PostgreSQL table in `table` |
| `io.kestra.plugin.jdbc.postgresql.CopyOut` with `table` set | The PostgreSQL table FEEDS the Pipeline |
| `io.kestra.plugin.jdbc.mysql.Batch` | Pipeline PRODUCES the MySQL table in `table` |
| `io.kestra.plugin.aws.s3.Upload` | Pipeline PRODUCES the S3 bucket |
| `io.kestra.plugin.aws.s3.Download`, `Downloads` | The S3 bucket FEEDS the Pipeline |

Tables are named the way their own plugin names them: PostgreSQL as `<database>.<schema>.<table>`, with the database from the JDBC URL and the schema `public` when the table name has none, and MySQL as `<database>.<table>`. A quoted table name, or a JDBC URL with several hosts, gives no lineage. Table MRNs carry the host and port of the JDBC URL as a hint, which Marmot resolves to the zone bound to that address. A bucket reached through `endpointOverride`, such as MinIO, carries that endpoint as a hint too.

Plugin defaults declared in the flow fill a URL or table the task leaves out. Defaults set on a namespace or on the server are not visible through the API, so a task relying on them gives no lineage. Kestra Enterprise's own asset lineage is not read.

## Signing in

Set `url` to the Kestra server, such as `http://kestra:8080`. For Kestra's basic authentication, set `username` to the email address and `password` to the password from `kestra.server.basic-auth`. For Kestra Enterprise, set `api_token` to an API token instead. Kestra has no sign-in that Marmot's identity or a connection could provide, so the plugin always uses these credentials. `tenant` defaults to `main`, the open-source edition's only tenant.

Discovery and the read tools need permission to read flows and executions. The write tools need permission to create and update executions and to update flows.

Set `namespaces` to catalog only some namespaces: each entry covers the namespace and every namespace below it. Flow-to-flow lineage is only drawn between flows the same run catalogues. A read that fails fails the run, so a denied read never empties what the catalog holds.

## Tools

| Tool | Risk | What it does |
|---|---|---|
| `get_execution` | Read | Returns an execution's state, start and end, labels, input names and the state of each task run |
| `list_executions` | Read | Returns a flow's most recent executions, newest first, optionally in one state |
| `get_execution_logs` | Read | Returns up to 200 log lines of an execution at a level or above, each cut to 1,000 characters |
| `trigger_execution` | Costly, irreversible | Starts an execution of a flow's current revision with typed inputs; refused while the flow is disabled |
| `kill_execution` | Costly, irreversible | Kills an execution that is still going, and the subflow executions it started |
| `restart_execution` | Bounded, self-healing | Restarts a failed execution from its failed tasks |
| `disable_flow` | Bounded, reversible | Disables a flow so its triggers start nothing; undone by `enable_flow` |
| `enable_flow` | Bounded, reversible | Enables a disabled flow; undone by `disable_flow` |

Write tools act only on the flows listed in `tools.flows`, as `namespace/flow_id`, or `namespace/*` for every flow in a namespace and the namespaces below it. Killing and restarting an execution follow its flow's entry. With `tools.flows` empty, no write is allowed; the reads need no entry.

```yaml
tools:
  flows:
    - "company.team/nightly_load"
    - "company.team.sandbox/*"
```

`trigger_execution` takes the inputs as a JSON object of input ID to value, such as `{"limit": 10, "region": "eu"}`. Each value is checked against the type the flow declares, its bounds and its choices, then by Kestra's own input check, before the plan is shown. Inputs left out take their defaults. Inputs of type `FILE`, `SECRET`, `YAML`, `ION` and `FORM` cannot be set through the tool, so a flow that needs one is started from Kestra.

Each write is planned first, and runs only while the flow or execution still looks as it did in the plan: an edited flow or an execution that has moved on refuses the approved change. An execution started by `trigger_execution` carries the labels `marmot.origin` (the task run) and `marmot.identity` (the person behind it). Kestra records disabling and enabling as a new revision of the flow.

## Triggers

`execution_failed` polls Kestra, every five minutes by default, and fires once for each execution of a watched flow that ends failed. It can also report executions that are killed or end with warnings. An execution that is restarted and fails again fires again. Executions that ended before the watch started are not reported. Watch a set of namespaces with `namespaces`, or single flows with `flows` as `namespace/flow_id`.
