#!/bin/sh
# Starts Pulsar standalone with the functions worker running functions as threads in the broker's JVM, so a function needs no process or memory of its own, and with the image's examples directory as the functions directory, so a function can be created from the example jar by file URL.
set -e
cd /pulsar
sed -i \
  -e 's#^functionRuntimeFactoryClassName:.*#functionRuntimeFactoryClassName: org.apache.pulsar.functions.runtime.thread.ThreadRuntimeFactory#' \
  -e '/^functionRuntimeFactoryConfigs:/,/^[a-zA-Z]/{/^ /d}' \
  -e '/^functionRuntimeFactoryConfigs:/a\  threadGroupName: functions' \
  -e 's#^functionsDirectory:.*#functionsDirectory: /pulsar/examples#' \
  conf/functions_worker.yml
# The bookie refuses writes once its disk is 99% full; a throwaway test bookie stores a few kilobytes, so it only stops at a full disk.
sed -i \
  -e 's#^diskUsageThreshold=.*#diskUsageThreshold=0.9999#' \
  -e 's#^diskUsageWarnThreshold=.*#diskUsageWarnThreshold=0.9999#' \
  conf/standalone.conf
exec bin/pulsar standalone --no-stream-storage
