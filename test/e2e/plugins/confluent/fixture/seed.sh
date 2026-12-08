# The SASL user and topics the confluent plugin test discovers. Runs inside the redpanda container with sh -s, over the internal plaintext listener and the admin API.
set -eu
rpk security user create marmot -p marmot-secret --mechanism SCRAM-SHA-256
rpk topic create orders -p 3 -r 1 -c retention.ms=86400000
rpk topic create customers -p 1 -r 1 -c cleanup.policy=compact
