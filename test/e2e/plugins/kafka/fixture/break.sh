# Break step for the proof that the test can fail: change one override the expectation pins.
set -eu
/opt/kafka/bin/kafka-configs.sh --bootstrap-server 127.0.0.1:18221 --alter --entity-type topics --entity-name orders --add-config retention.ms=3600000
