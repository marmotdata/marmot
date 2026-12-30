The Airflow plugin reads DAGs, their tasks and recent runs from Airflow's stable REST API, and turns Airflow Datasets (Assets in Airflow 3) into lineage between each DAG and the tables, buckets and topics it reads and writes.

## Supported versions

| Airflow | API | Sign-in |
|---|---|---|
| 2.0 to 2.x (2.4+ for Dataset lineage) | `/api/v1` | basic auth or an API token |
| 3.x (tested on 3.1) | `/api/v2` | a JWT from `/auth/token` for the username and password, or an API token |

The plugin picks the API by itself: it asks `/api/v2/version`, which only Airflow 3 serves, and falls back to `/api/v1`. On Airflow 3 the plugin signs in once per run and sends the token it gets back; an `api_token` is sent as it is. Airflow 3's timetable summary (a cron expression, or `Asset` for an asset-scheduled DAG) is recorded as `schedule_interval`, and a DAG is active while Airflow does not mark it stale.

## Before you start

The REST API must accept the sign-in you choose. On Airflow 2, for a username and password, enable basic auth in `airflow.cfg`:

```ini
[api]
auth_backends = airflow.api.auth.backend.basic_auth
```

With an API token, the plugin sends it as `Authorization: Bearer <token>`. The account reads DAGs, tasks, DAG runs, datasets and dataset events; Airflow's built-in Viewer role covers these, and also the task instances and task logs.

Each DAG's newest three failed runs carry the error of the first task that failed, read from that task's log. An account that may not read logs still gets the runs, without their errors.

Tools that change Airflow act only on the DAGs listed under `tools.dags`, which is empty unless you set it. For those, the account also needs to edit DAGs, create DAG runs and edit task instances; Airflow's built-in User role covers all three.

## Naming

A DAG is named by its `dag_id` and a task by its DAG and task id, for example `mrn://asset/task/airflow/etl.load`. Set `zone` when you catalogue more than one Airflow, for example `mrn://asset/pipeline/airflow@prod/etl`.

Dataset URIs are turned into the asset the owning plugin catalogues. PostgreSQL and Redshift URIs (`postgres://host:5432/<database>/<schema>/<table>`) become `<database>.<schema>.<table>`, MySQL (`mysql://host/<database>/<table>`) becomes `<database>.<table>`, and BigQuery (`bigquery://<project>/<dataset>/<table>` or `bigquery:<project>.<dataset>.<table>`) becomes `<project>.<dataset>.<table>`. S3 and GCS stay at the bucket and Kafka at the topic. The host in the URI is passed on so Marmot can pick the zone that owns it.
