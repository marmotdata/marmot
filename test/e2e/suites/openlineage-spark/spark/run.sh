#!/usr/bin/env bash
# Runs job.py in local-mode Spark (docker) with openlineage-spark sending events to $OPENLINEAGE_URL.
#
# Env:
#   OPENLINEAGE_URL        required, base URL (the client appends /api/v1/lineage)
#   OPENLINEAGE_API_KEY    optional, sent as a bearer token
#   OPENLINEAGE_NAMESPACE  optional, job namespace (default spark-shop)
#   SPARK_JAR_CACHE        optional, host dir the openlineage-spark jar is downloaded to (default .jars in this dir)
#   SPARK_MEMORY           optional, container memory limit (default 2g)
#
# Exits 75 when the Spark image or the openlineage-spark jar cannot be fetched, so the e2e runner reports SKIP-INFRA rather than a failure.
set -euo pipefail

cd "$(dirname "$0")"

: "${OPENLINEAGE_URL:?OPENLINEAGE_URL must be set}"
NAMESPACE="${OPENLINEAGE_NAMESPACE:-spark-shop}"
# apache/spark:4.0.5-scala2.13-java17-python3-ubuntu, pinned by digest (test/e2e/manifest.json suites.openlineage-spark).
IMAGE="apache/spark@sha256:45eb1b8261a89bc7692be05aa4664676856f1c886cecc7b97b4e10f635b45b3c"
# The listener is one shaded jar with no dependencies, fetched on the host and checked against a pinned digest; resolving it with spark.jars.packages inside the container failed on GitHub runners with Ivy reporting only "not found".
OL_VERSION="1.55.0"
OL_SHA256="da278ffadc9c43b063169d3991890a97924d5bb1d21954c65e2fe785dd373d70"
OL_URL="https://repo1.maven.org/maven2/io/openlineage/openlineage-spark_2.13/${OL_VERSION}/openlineage-spark_2.13-${OL_VERSION}.jar"
JARS="${SPARK_JAR_CACHE:-$PWD/.jars}"
OL_JAR="openlineage-spark_2.13-${OL_VERSION}.jar"

# Everything the job reads and writes lives under /data in the container, so dataset names are the same on every machine.
rm -rf work
mkdir -p work/input "$JARS"
cp input/customers.csv work/input/

if ! echo "${OL_SHA256}  ${JARS}/${OL_JAR}" | sha256sum --check --status 2>/dev/null; then
  curl --fail --silent --show-error --location --retry 3 --output "${JARS}/${OL_JAR}.part" "$OL_URL" || exit 75
  # A digest mismatch is not infrastructure: the pinned artefact changed, so fail loudly.
  echo "${OL_SHA256}  ${JARS}/${OL_JAR}.part" | sha256sum --check --quiet || { echo "openlineage-spark jar digest mismatch" >&2; exit 1; }
  mv "${JARS}/${OL_JAR}.part" "${JARS}/${OL_JAR}"
fi

docker image inspect "$IMAGE" >/dev/null 2>&1 || docker pull --quiet "$IMAGE" >/dev/null || exit 75

auth=()
if [[ -n "${OPENLINEAGE_API_KEY:-}" ]]; then
  auth=(--conf spark.openlineage.transport.auth.type=api_key --conf "spark.openlineage.transport.auth.apiKey=${OPENLINEAGE_API_KEY}")
fi

# Write files as the invoking user: under rootless docker that user is root inside the container. Any other uid is missing from the image's /etc/passwd, which leaves Java without a user name or home (Ivy then refuses "?/.ivy2" and Hadoop's login fails), so the image's passwd plus a line for that uid is mounted over it.
passwd=()
if docker info --format '{{.SecurityOptions}}' | grep -q rootless; then
  run_as="0:0"
else
  run_as="$(id -u):$(id -g)"
  docker run --rm --entrypoint cat "$IMAGE" /etc/passwd > .passwd
  echo "e2e:x:$(id -u):$(id -g)::/tmp:/bin/sh" >> .passwd
  passwd=(-v "$PWD/.passwd:/etc/passwd:ro")
fi

docker run --rm --network host --memory "${SPARK_MEMORY:-2g}" \
  --add-host "$(uname -n):127.0.0.1" \
  --user "$run_as" \
  "${passwd[@]}" \
  -e HOME=/tmp -e HADOOP_USER_NAME=spark -e SPARK_USER=spark -e SPARK_LOCAL_HOSTNAME=localhost \
  -v "$PWD/job.py:/job/job.py:ro" \
  -v "$PWD/work:/data" \
  -v "$JARS/$OL_JAR:/jars/$OL_JAR:ro" \
  "$IMAGE" \
  /opt/spark/bin/spark-submit \
    --master 'local[1]' \
    --name shop_orders \
    --jars "/jars/$OL_JAR" \
    --conf spark.extraListeners=io.openlineage.spark.agent.OpenLineageSparkListener \
    --conf spark.openlineage.transport.type=http \
    --conf "spark.openlineage.transport.url=${OPENLINEAGE_URL}" \
    --conf "spark.openlineage.namespace=${NAMESPACE}" \
    --conf spark.sql.catalogImplementation=in-memory \
    --conf spark.sql.warehouse.dir=/data/warehouse \
    --conf spark.sql.shuffle.partitions=1 \
    --conf spark.ui.enabled=false \
    --conf spark.driver.host=127.0.0.1 \
    "${auth[@]}" \
    /job/job.py
