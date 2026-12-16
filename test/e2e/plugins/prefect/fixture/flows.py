"""The flows the prefect plugin test runs: orders-etl (three tasks passing results along) and cleanup (one task)."""

from prefect import flow, task


@task(tags=["io"])
def extract():
    return [1, 2, 3]


@task
def transform(rows):
    return [r * 2 for r in rows]


@task(tags=["io"])
def load(rows):
    return len(rows)


@flow(name="orders-etl")
def orders_etl():
    load(transform(extract()))


@task
def purge():
    return 0


@flow(name="cleanup")
def cleanup():
    purge()
