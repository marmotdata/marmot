# Topics the kafka plugin test discovers. Runs inside the kafka container with sh -s.
set -eu
k=/opt/kafka/bin
b="--bootstrap-server 127.0.0.1:18221"
# orders: three partitions with two topic-level overrides the plugin maps to snake_case keys.
$k/kafka-topics.sh $b --create --if-not-exists --topic orders --partitions 3 --replication-factor 1 --config retention.ms=86400000 --config max.message.bytes=2097152
# customers: compacted, with min.insync.replicas set explicitly and one key the plugin does not map (compression.type).
$k/kafka-topics.sh $b --create --if-not-exists --topic customers --partitions 1 --replication-factor 1 --config cleanup.policy=compact --config min.insync.replicas=1 --config compression.type=lz4
# payments.v1: a dot in the name, no overrides.
$k/kafka-topics.sh $b --create --if-not-exists --topic payments.v1 --partitions 2 --replication-factor 1
# Audit_Log: upper case in the name, which the MRN lowercases but the asset name keeps.
$k/kafka-topics.sh $b --create --if-not-exists --topic Audit_Log --partitions 1 --replication-factor 1 --config segment.ms=3600000 --config delete.retention.ms=60000 --config retention.bytes=1048576 --config segment.bytes=1048576
