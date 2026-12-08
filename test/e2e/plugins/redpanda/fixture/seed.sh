# Topics the redpanda plugin test discovers. Runs inside the redpanda container with sh -s.
set -eu
r="rpk -X brokers=127.0.0.1:18222"
$r topic create orders -p 3 -r 1 -c retention.ms=86400000
$r topic create customers -p 1 -r 1 -c cleanup.policy=compact
