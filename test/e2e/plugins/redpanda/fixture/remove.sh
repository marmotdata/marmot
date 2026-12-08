# Removal step: delete one topic.
set -eu
rpk -X brokers=127.0.0.1:18222 topic delete customers
