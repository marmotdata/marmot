# flink

- **Service**: a Flink 1.20 session cluster, one JobManager and one TaskManager with two slots (`compose.yml`). The JobManager REST port is published on the fixed host port 18225 because the removal step restarts it and a restarted container would get a new random port.
- **Fixture**: `fixture/jobs.json` lists example jobs shipped in the image, which the test uploads through `POST /jars/upload` and runs through `POST /jars/{id}/run` in order, waiting for each to reach its final state: WordCount twice (both FINISHED, so the older one is named `WordCount (<job id>)`) and SocketWindowWordCount pointed at a closed port (FAILED). Job ids from the submissions fill `${JID_*}` in expected.json.
- **Expected**: a Pipeline per job and a Task per vertex with CONTAINS and DEPENDS_ON edges. Times, durations, byte counts, the failure stack trace and one operator description naming a lambda class are volatile; record counts come from WordCount's fixed 287-word input.
- **Removal**: a JobManager lists its jobs until it restarts (plugins/flink/flink/client.go), so the test restarts it and expects every asset withdrawn and deleted (web/docs/docs/MRNs/index.md).
- **Break**: `fixture/break.json` runs WordCount once more, which takes the bare name.
- **Limits**: run history is emitted by the plugin but not asserted (the harness has no run history helper); no running job, because its metrics change between runs.
