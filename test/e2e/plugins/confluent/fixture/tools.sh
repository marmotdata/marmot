# Seed for the tools test, run after discovery is checked: 30 messages on orders and the consumer group e2e-billing, with no members, committed at the start of each partition so it is 30 behind. Runs inside the redpanda container with sh -s, over the internal plaintext listener.
set -eu
seq 1 30 | rpk topic produce orders >/dev/null
rpk group seek e2e-billing --to start --topics orders --allow-new-topics >/dev/null
