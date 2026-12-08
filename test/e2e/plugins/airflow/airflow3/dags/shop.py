"""The DAGs the airflow plugin test discovers on Airflow 3, the same shape as the Airflow 2 fixture in Airflow 3's own SDK: Assets replace Datasets. E2E_PREFIX makes the asset URIs that point at other systems unique to the run, because their MRNs carry no zone."""

import os
from datetime import datetime

from airflow.providers.standard.operators.bash import BashOperator
from airflow.providers.standard.operators.empty import EmptyOperator
from airflow.sdk import DAG, Asset

PREFIX = os.environ.get("E2E_PREFIX", "e2e")
ORDERS_TABLE = Asset(f"postgres://warehouse:5432/{PREFIX}/public/orders")
LAKE = Asset(f"s3://{PREFIX}-lake/orders/")
SUMMARY = Asset("daily_summary")

with DAG(
    dag_id="orders_etl",
    description="Loads orders into the warehouse",
    schedule="@daily",
    start_date=datetime(2026, 1, 1),
    catchup=False,
    default_args={"owner": "data-eng"},
    tags=["sales"],
):
    extract = EmptyOperator(task_id="extract")
    transform = BashOperator(task_id="transform", bash_command="echo transform", retries=2)
    load = BashOperator(task_id="load", bash_command="echo load", outlets=[ORDERS_TABLE, LAKE])
    extract >> transform >> load

with DAG(
    dag_id="orders_report",
    description="Builds the daily report when orders land",
    schedule=[ORDERS_TABLE],
    start_date=datetime(2026, 1, 1),
    catchup=False,
    default_args={"owner": "analytics"},
):
    BashOperator(task_id="report", bash_command="echo report", outlets=[SUMMARY])

with DAG(
    dag_id="cleanup",
    description="Removes temporary files",
    schedule=None,
    start_date=datetime(2026, 1, 1),
    catchup=False,
    default_args={"owner": "platform"},
):
    EmptyOperator(task_id="purge")
