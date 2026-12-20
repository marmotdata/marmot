The Temporal plugin catalogues the namespaces, schedules, workflow types, task queues and Nexus endpoints of a Temporal service, self-hosted or on Temporal Cloud. Lineage shows which schedule starts which workflow type, which task queues each workflow type and Nexus endpoint depend on, and what each namespace holds.

| Asset | MRN | Lineage |
|---|---|---|
| Namespace | `mrn://asset/namespace/temporal/<namespace>` | `CONTAINS` each schedule, workflow type and task queue in it |
| Schedule | `mrn://asset/schedule/temporal/<namespace>.<schedule-id>` | `TRIGGERS` the workflow type it starts |
| Workflow | `mrn://asset/workflow/temporal/<namespace>.<workflow-type>` | |
| Task queue | `mrn://asset/task-queue/temporal/<namespace>.<task-queue>` | `DEPENDS_ON` to each workflow type and Nexus endpoint that uses it |
| Nexus endpoint | `mrn://asset/nexus-endpoint/temporal/<endpoint-name>` | |

The plugin talks to the Temporal frontend service over gRPC, the one interface every Temporal server and Temporal Cloud serve, using the generated service stubs of `go.temporal.io/api` without the Temporal SDK's worker code.

Temporal keeps no list of workflow types, so the plugin finds them in the visibility store: every type with an execution that started in the last `workflow_lookback_days` days or is still running, plus every type a schedule starts. It asks for one execution at a time of a type not yet seen, so a run makes one query per workflow type and per task queue rather than reading every execution. A workflow type that has not run within the lookback and that no schedule starts is withdrawn. MRNs are lower case, so two workflow types whose names differ only in case fail the run.

Metadata holds what stays put between runs: a schedule's calendar, action and policies, and whether it is paused, but not its action counts, recent runs or next run times; a workflow type's task queues, but not its execution counts or last status. The server stores a cron string as a calendar, and the plugin writes it back in cron form, so `0 6 * * *` reads as `0 6 * * *`.

## Signing in

For a self-hosted server without authentication, set `host_port` to the frontend address, such as `temporal.internal:7233`.

For Temporal Cloud, or a server that checks clients:

- **API key**: create one in Temporal Cloud and set it as `api_key`. Set `host_port` to the namespace's gRPC endpoint and name the namespace in `namespaces`. TLS turns on by itself.
- **Client certificate**: set `client_certificate` and `client_key` to the PEM certificate and key the namespace accepts. TLS turns on by itself.
- **A private CA**: set `ca_certificate` to the CA's PEM certificate, and `server_name` when the certificate names another host.

A read-only role is enough to catalogue a namespace. Temporal Cloud does not let a namespace's credentials list namespaces, so name them in `namespaces` there.

## Configuration

```yaml
host_port: "orders.a1b2c.tmprl.cloud:7233"
namespaces:
  - "orders.a1b2c"
api_key: "${TEMPORAL_API_KEY}"
workflow_lookback_days: 30
tags:
  - "temporal"
```

| Setting | Default | What it does |
|---|---|---|
| `host_port` | | Frontend address as host and port |
| `namespaces` | every namespace but `temporal-system` | Namespaces to catalogue |
| `api_key` | | API key, sent as a bearer token over TLS only |
| `tls` | `false` | Connect over TLS; always on with an API key or a client certificate |
| `ca_certificate` | system roots | PEM CA certificate to trust instead |
| `client_certificate`, `client_key` | | PEM client certificate and key for mutual TLS |
| `server_name` | the host of `host_port` | Name to check the server's certificate against |
| `include_schedules` | `true` | Catalogue schedules |
| `include_workflow_types` | `true` | Catalogue workflow types found in the visibility store |
| `include_task_queues` | `true` | Catalogue the task queues that workflows, schedules and endpoints use |
| `include_nexus_endpoints` | `false` | Catalogue the server's Nexus endpoints; Temporal Cloud manages them in its own API, so leave it off there |
| `workflow_lookback_days` | `30` | How far back executions count when finding workflow types, from 1 to 365 |
| `max_workflow_types` | `500` | Most workflow types per namespace; more fails the run |
| `tools.namespaces` | | Namespaces whose schedules and workflows tools may change; empty allows no changes |
| `tools.allow_terminate` | `false` | Let `terminate_workflow` run |

## Removal and failures

An object Temporal stops returning is withdrawn on the next run, as the MRNs page of the Marmot docs describes: a deleted schedule, a workflow type with no execution left in the lookback, or a task queue nothing uses any more. Any read that fails fails the whole run, such as a namespace the credentials may not describe, a schedule they may not read or a Nexus listing the server refuses. A denied read therefore never wipes metadata or reads as a removal. A schedule deleted between being listed and being described is skipped, since the visibility store can trail a deletion.

The visibility store is eventually consistent: a workflow started or a schedule created seconds before a run may only show on the next one.

## Tools

Tools run only in a runner that allows them. Reads need the namespace to be one the pipeline catalogues. Every change needs the namespace in `tools.namespaces`, and Temporal records the task run as the change's identity, reason or note.

| Tool | Changes | Risk | Undone by |
|---|---|---|---|
| `describe_workflow` | Nothing: one execution with its pending activities and child workflows | Read | |
| `list_workflow_executions` | Nothing: the most recent executions of a workflow type, optionally of one status | Read | |
| `describe_schedule` | Nothing: one schedule with its recent and next actions | Read | |
| `trigger_schedule` | Starts the schedule's workflow once now | Costly, irreversible | |
| `pause_schedule` | Pauses a schedule, with the reason as its notes | Bounded | `unpause_schedule` |
| `unpause_schedule` | Unpauses a paused schedule | Bounded | `pause_schedule` |
| `cancel_workflow` | Asks a running execution to cancel | Costly, irreversible | |
| `terminate_workflow` | Stops a running execution at once, running none of its code; needs `tools.allow_terminate` | Destructive, irreversible | |

Each change is planned first. Temporal's calls take no version, so execution reads the target again and refuses when it changed since the plan: a schedule another client updated, or a workflow whose latest run is no longer the planned one. Cancel and terminate name the planned run, so a newer run of the same workflow is never the one stopped. Pausing and unpausing wait up to ten seconds for the schedule to apply the change. No tool signals a workflow, since a signal's payload has no type the plugin could check. Failure messages, workflow IDs and notes come back marked untrusted, because workflow code and people write them.

## Trigger

The `workflow_failed` trigger watches the workflow types its policy names in one namespace. It fires once per execution that closes as failed or timed out, and as terminated when the policy asks for it, from when the watch starts. Each event names the execution, its workflow type, run ID and task queue. It polls the visibility store every `poll_seconds`, 60 by default, and each poll reaches two minutes back to catch records that arrive late, without reporting an execution twice.
