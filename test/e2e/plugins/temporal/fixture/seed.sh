#!/bin/sh
# Seeds the Temporal dev server with the temporal CLI in its own image. No worker runs, so started workflows stay running until they time out or are terminated.
#
#   sh seed.sh seed     the fixture
#   sh seed.sh break    the fixture, with hourly-invoices paused
#   sh seed.sh remove   delete the hourly-invoices schedule and the RefundCleanup execution
set -eu

mode="${1:-seed}"
ns=orders
t() { temporal --address 127.0.0.1:7233 "$@"; }

# wait_for <description> <command...>: retries the command for up to 60 seconds, as a new namespace and visibility records take a moment to appear.
wait_for() {
	what="$1"
	shift
	for _ in $(seq 1 120); do
		if "$@" >/dev/null 2>&1; then
			return 0
		fi
		sleep 0.5
	done
	echo "timed out waiting for $what" >&2
	exit 1
}

count_is() { # count_is <n> <query>
	[ "$(t workflow count -n "$ns" -q "$2" | grep -o '[0-9]*' | head -1)" = "$1" ]
}

schedules_are() { # schedules_are <ids separated by spaces>
	[ "$(t schedule list -n "$ns" | awk 'NR > 1 {print $1}' | sort | tr '\n' ' ')" = "$1 " ]
}

if [ "$mode" = remove ]; then
	t schedule delete -n "$ns" --schedule-id hourly-invoices
	t workflow delete -n "$ns" --workflow-id refund-cleanup-1 --yes
	wait_for "the schedule to leave visibility" schedules_are "nightly-orders"
	wait_for "the RefundCleanup execution to leave visibility" count_is 0 "WorkflowType = 'RefundCleanup'"
	exit 0
fi

t operator namespace create --namespace "$ns" --retention 72h --description "Order processing" --email orders-team@example.com
wait_for "namespace $ns" t workflow list -n "$ns" --limit 1

t schedule create -n "$ns" --schedule-id nightly-orders --cron "0 6 * * *" \
	--workflow-id orders-etl-nightly --task-queue etl --type OrdersETL \
	--overlap-policy BufferOne --catchup-window 10m --paused --notes "Paused until the warehouse migration ends"

hourly_pause=""
if [ "$mode" = break ]; then
	hourly_pause="--paused"
fi
# shellcheck disable=SC2086
t schedule create -n "$ns" --schedule-id hourly-invoices --cron "15 4 1 * *" \
	--workflow-id invoice-sync-monthly --task-queue billing --type InvoiceSync \
	--overlap-policy Skip --catchup-window 1h $hourly_pause

t workflow start -n "$ns" --workflow-id orders-etl-1 --task-queue etl --type OrdersETL
t workflow start -n "$ns" --workflow-id orders-etl-2 --task-queue etl --type OrdersETL --execution-timeout 2s
t workflow start -n "$ns" --workflow-id invoice-sync-1 --task-queue billing --type InvoiceSync
t workflow start -n "$ns" --workflow-id refund-cleanup-1 --task-queue maintenance --type RefundCleanup
t workflow terminate -n "$ns" --workflow-id refund-cleanup-1 --reason "seeded as closed"

t operator nexus endpoint create --name payments-endpoint --target-namespace "$ns" --target-task-queue payments \
	--description-file /fixture/nexus-description.md

wait_for "four executions in visibility" count_is 4 "ExecutionStatus != 'Unspecified'"
wait_for "orders-etl-2 to time out" count_is 1 "WorkflowId = 'orders-etl-2' AND ExecutionStatus = 'TimedOut'"
wait_for "refund-cleanup-1 to show as terminated" count_is 1 "WorkflowId = 'refund-cleanup-1' AND ExecutionStatus = 'Terminated'"
wait_for "both schedules in visibility" schedules_are "hourly-invoices nightly-orders"
