# Removal step: delete one topic.
set -eu
/opt/kafka/bin/kafka-topics.sh --bootstrap-server 127.0.0.1:18221 --delete --topic payments.v1
