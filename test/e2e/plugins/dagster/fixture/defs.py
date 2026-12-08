"""The code location the dagster plugin test discovers: two software-defined assets with a schema, column lineage and a warehouse table, an asset job, and an op job with a schedule and a sensor.

The test changes what is defined by touching marker files and reloading the location: /tmp/e2e-remove drops cleanup_job (with its schedule and sensor), /tmp/e2e-break changes raw_orders' description.
"""

import os

from dagster import (
    AssetKey,
    Definitions,
    In,
    MetadataValue,
    RunRequest,
    ScheduleDefinition,
    TableColumn,
    TableColumnConstraints,
    TableColumnDep,
    TableColumnLineage,
    TableSchema,
    asset,
    define_asset_job,
    job,
    op,
    sensor,
)

REMOVED = os.path.exists("/tmp/e2e-remove")
BROKEN = os.path.exists("/tmp/e2e-break")


@asset(
    group_name="ingest",
    compute_kind="python",
    description="Orders copied from the shop API" if not BROKEN else "Orders copied from somewhere else",
    metadata={
        "owner_team": "data-eng",
        "Source URL": MetadataValue.url("https://shop.example.com/api/orders"),
        "dagster/column_schema": TableSchema(
            columns=[
                TableColumn("id", "integer", description="Order id", constraints=TableColumnConstraints(nullable=False)),
                TableColumn("amount", "double"),
            ]
        ),
    },
)
def raw_orders():
    return None


@asset(
    deps=[raw_orders],
    group_name="analytics",
    compute_kind="duckdb",
    description="Cleaned orders",
    metadata={
        "dagster/table_name": "warehouse.main.orders_clean",
        "dagster/column_lineage": TableColumnLineage(
            deps_by_column={
                "order_id": [TableColumnDep(asset_key=AssetKey("raw_orders"), column_name="id")],
                "total": [TableColumnDep(asset_key=AssetKey("raw_orders"), column_name="amount")],
            }
        ),
    },
)
def orders_clean():
    return None


orders_job = define_asset_job("orders_job", selection=[raw_orders, orders_clean], description="Builds the order assets")


@op(description="Lists stale files")
def list_files():
    return []


@op(ins={"files": In()})
def delete_files(files):
    return None


@job(description="Deletes stale files", tags={"team": "platform", ".hidden": "x"})
def cleanup_job():
    delete_files(list_files())


cleanup_schedule = ScheduleDefinition(name="nightly_cleanup", job=cleanup_job, cron_schedule="0 3 * * *")


@sensor(name="cleanup_sensor", job=cleanup_job)
def cleanup_sensor():
    yield RunRequest(run_key=None)


jobs = [orders_job]
schedules = []
sensors = []
if not REMOVED:
    jobs.append(cleanup_job)
    schedules.append(cleanup_schedule)
    sensors.append(cleanup_sensor)

defs = Definitions(assets=[raw_orders, orders_clean], jobs=jobs, schedules=schedules, sensors=sensors)
