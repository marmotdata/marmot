# Seed for the tools test, run after discovery is checked: 30 messages on orders and the consumer group e2e-billing, with no members, committed at the start of each partition so it is 30 behind. Runs inside the kafka container with sh -s.
set -eu
k=/opt/kafka/bin
b="--bootstrap-server 127.0.0.1:9092"
seq 1 30 | $k/kafka-console-producer.sh $b --topic orders
$k/kafka-consumer-groups.sh $b --group e2e-billing --topic orders --reset-offsets --to-earliest --execute >/dev/null
