"""Seeds the Prefect server through its own client: runs both flows once, then gives orders-etl a work pool and a scheduled deployment.

  python seed.py          seed
  python seed.py break    seed, but with a different deployment description
  python seed.py remove   delete the cleanup flow (and its runs)
  python seed.py fail     run the broken flow, which fails, and print the run's ID
  python seed.py tools    give the broken flow an on-demand deployment, with no schedule, for the tools and the trigger
"""

import sys

sys.path.insert(0, "/fixture")

from prefect import get_client  # noqa: E402
from prefect.client.schemas.actions import DeploymentScheduleCreate, WorkPoolCreate  # noqa: E402
from prefect.client.schemas.schedules import CronSchedule  # noqa: E402

mode = sys.argv[1] if len(sys.argv) > 1 else "seed"

with get_client(sync_client=True) as client:
    if mode == "remove":
        client.delete_flow(client.read_flow_by_name("cleanup").id)
        sys.exit(0)

    import flows

    if mode == "fail":
        print("FAILED_RUN", flows.broken(return_state=True).state_details.flow_run_id)
        sys.exit(0)

    if mode == "tools":
        client.create_deployment(
            flow_id=client.create_flow(flows.broken),
            name="on-demand",
            entrypoint="flows.py:broken",
            path="/fixture",
            work_pool_name="local-pool",
            parameter_openapi_schema=flows.broken.parameters.model_dump(mode="json"),
            paused=False,
        )
        sys.exit(0)

    flows.orders_etl()
    flows.cleanup()

    client.create_work_pool(WorkPoolCreate(name="local-pool", type="process"))
    flow_id = client.read_flow_by_name("orders-etl").id
    client.create_deployment(
        flow_id=flow_id,
        name="nightly",
        description="Loads yesterday's orders" if mode != "break" else "Loads something else",
        tags=["etl"],
        entrypoint="flows.py:orders_etl",
        work_pool_name="local-pool",
        schedules=[DeploymentScheduleCreate(schedule=CronSchedule(cron="0 6 * * *"), active=True)],
        paused=False,
    )
