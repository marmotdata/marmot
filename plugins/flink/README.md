The Flink plugin reads the JobManager REST API. Each job becomes a Pipeline and each vertex of its job graph a Task, with CONTAINS edges from the Pipeline to its Tasks and DEPENDS_ON edges between Tasks taken from the job plan. The timestamps Flink keeps for a job's state changes are recorded as run history.

The JobManager API needs no credentials. `username`/`password` and `token` are for a proxy placed in front of it.

## Naming

Flink lets several jobs share a name. The most recently started one keeps the bare name and the others are named `<name> (<jid>)`. A Task's MRN is `mrn://asset/task/flink/<pipeline name>.<vertex name>`. Set `zone` when you catalogue more than one JobManager, for example `mrn://asset/pipeline/flink@prod/wordcount`.

The JobManager keeps listing finished, failed and cancelled jobs until it restarts, and they are discovered by default. Set `include_completed: false` to keep only running jobs.
