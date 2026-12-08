# Break step: change an override the expectation pins.
set -eu
rpk topic alter-config orders --set retention.ms=3600000
