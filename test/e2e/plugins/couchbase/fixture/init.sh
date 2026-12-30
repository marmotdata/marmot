# Initialises the node and creates the bucket, scope and collections the couchbase plugin test discovers. Runs inside the container with bash -s. Couchbase applies some steps asynchronously, so the loops wait with a deadline.
set -eu
cli=/opt/couchbase/bin/couchbase-cli
auth="-c 127.0.0.1 -u Administrator -p password"
$cli node-init -c 127.0.0.1 -u Administrator -p password --node-init-hostname 127.0.0.1
$cli cluster-init -c 127.0.0.1 --cluster-username Administrator --cluster-password password \
  --services data,index,query --cluster-ramsize 256 --cluster-index-ramsize 256 --index-storage-setting default
# A node that was just initialised may not list its buckets yet, and bucket-create asks for that list first.
for _ in $(seq 60); do $cli bucket-list $auth >/dev/null 2>&1 && break; sleep 1; done
$cli bucket-create $auth --bucket shop --bucket-type couchbase --bucket-ramsize 128 --bucket-replica 0 --enable-flush 1 --storage-backend couchstore --wait
$cli collection-manage $auth --bucket shop --create-scope sales
$cli collection-manage $auth --bucket shop --create-collection sales.orders
$cli collection-manage $auth --bucket shop --create-collection sales.customers
