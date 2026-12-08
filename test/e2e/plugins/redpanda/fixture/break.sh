# Break step: change an override the expectation pins.
set -eu
rpk -X brokers=127.0.0.1:18222 topic alter-config orders --set retention.ms=3600000
