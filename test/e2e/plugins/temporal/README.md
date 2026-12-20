# temporal

The Temporal CLI's dev server (`temporal server start-dev`, Server 1.33.0, in-memory SQLite) from the pinned `temporalio/temporal` image, which is 139 MB and holds about 125 MiB once seeded.

`fixture/seed.sh` seeds it with the `temporal` CLI in the same container, so no worker image is needed: it creates the `orders` namespace with a description, owner and 72h retention; schedules `nightly-orders` (paused, with notes) and `hourly-invoices`; four executions that no worker ever picks up (two OrdersETL on `etl`, one of them timed out, InvoiceSync on `billing` and RefundCleanup on `maintenance`, terminated); and the Nexus endpoint `payments-endpoint`, which targets `orders/payments`. It waits until the visibility store shows all of it. `seed.sh break` creates `hourly-invoices` paused; `seed.sh remove` deletes that schedule and the RefundCleanup execution.

Removal asserts what web/docs/docs/MRNs/index.md documents: the deleted schedule, the RefundCleanup workflow type and the `maintenance` task queue are deleted with their edges, and InvoiceSync stays because its execution still runs.

With no worker, no execution completes or fails by itself, so workflow types come only from running, timed-out and terminated executions. Tools and the `workflow_failed` trigger have no path through this harness; they are unit-tested in `plugins/temporal`, where `TestAgainstTemporal` also runs a read and the pause, undo and cancel writes over the wire when `TEMPORAL_TEST_ADDRESS` names a dev server.
