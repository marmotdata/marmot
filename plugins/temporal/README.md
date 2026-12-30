The Temporal plugin catalogues the namespaces, schedules, workflow types, task queues and Nexus endpoints of a Temporal service, self-hosted or on Temporal Cloud. Lineage shows which schedule starts which workflow type, which task queues each workflow type and Nexus endpoint depend on, and what each namespace holds. It talks to the Temporal frontend service over gRPC, which every Temporal server and Temporal Cloud serve.

Temporal keeps no list of workflow types, so the plugin finds them in the visibility store: every type with an execution that started within the lookback or is still running, plus every type a schedule starts. It asks for one execution at a time of a type not yet seen, so a run makes one query per workflow type and task queue rather than reading every execution. The visibility store is eventually consistent, so a workflow started or a schedule created seconds before a run may only show on the next one.

Action counts, recent runs, next run times, execution counts and last status change all the time, so they are left out. A cron string is stored by the server as a calendar, and the plugin writes it back in cron form. Any failed read, such as a namespace the credentials may not describe, fails the whole run, so a denied read never wipes metadata or reads as a removal.

## Before you start

A read-only role is enough to catalogue a namespace. On Temporal Cloud, use the namespace's gRPC endpoint with an API key or the client certificate the namespace accepts, and name the namespaces, since a namespace's credentials cannot list them there. Temporal records the task run, chat turn or MCP call as the identity, reason or note of every change a tool makes.

## Naming

Schedules, workflow types and task queues are named by their namespace and name, for example `mrn://asset/workflow/temporal/orders.processorder`; Nexus endpoints take their name alone. MRNs are lower case, so two workflow types whose names differ only in case fail the run.
