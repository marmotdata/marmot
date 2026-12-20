# Seed for the tools test, run after discovery is checked: 30 messages on orders and the consumer group e2e-billing, with no members, committed at the start of each partition so it is 30 behind. Runs inside the redpanda container with sh -s.
set -eu
r="rpk -X brokers=127.0.0.1:9092"
seq 1 30 | $r topic produce orders >/dev/null
$r group seek e2e-billing --to start --topics orders --allow-new-topics >/dev/null
