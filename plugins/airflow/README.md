The Airflow plugin reads DAGs, their tasks and recent runs from Airflow's stable REST API (`/api/v1`), and turns Airflow Datasets into lineage between each DAG and the tables, buckets and topics it reads and writes.

## Before you start

You need Airflow 2.0 or later, and 2.4 or later for Dataset lineage. The REST API must accept the sign-in you choose. For a username and password, enable basic auth in `airflow.cfg`:

```ini
[api]
auth_backends = airflow.api.auth.backend.basic_auth
```

With an API token, the plugin sends it as `Authorization: Bearer <token>`. The account reads DAGs, tasks, DAG runs, datasets and dataset events; Airflow's built-in Viewer role covers these.

## Naming

A DAG is named by its `dag_id` and a task by its DAG and task id, for example `mrn://asset/task/airflow/etl.load`. Set `zone` when you catalogue more than one Airflow, for example `mrn://asset/pipeline/airflow@prod/etl`.

Dataset URIs are turned into the asset the owning plugin catalogues. PostgreSQL and Redshift URIs (`postgres://host:5432/<database>/<schema>/<table>`) become `<database>.<schema>.<table>`, MySQL (`mysql://host/<database>/<table>`) becomes `<database>.<table>`, and BigQuery (`bigquery://<project>/<dataset>/<table>` or `bigquery:<project>.<dataset>.<table>`) becomes `<project>.<dataset>.<table>`. S3 and GCS stay at the bucket and Kafka at the topic. The host in the URI is passed on so Marmot can pick the zone that owns it.
