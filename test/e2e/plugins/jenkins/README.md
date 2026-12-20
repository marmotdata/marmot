# Jenkins fixture

The test runs the official `jenkins/jenkins` LTS image with no plugins installed, so nothing is downloaded at test time. `fixture/ref` is mounted as the image's reference directory, which the entrypoint copies into a fresh `JENKINS_HOME` on every start:

- `jobs/*/config.xml` are four freestyle jobs. `orders-etl` runs on the built-in node every night and starts `orders-report` when it succeeds. `orders-report` takes string, choice, boolean and password parameters and always fails. `nightly-cleanup` is disabled, polls source control and has a `ReverseBuildTrigger` on `orders-etl`. `deploy-api` takes a choice and a string parameter and sleeps for five minutes, for the tool test.
- `init.groovy.d/seed.groovy` turns on security with one account, `admin`/`admin`, gives the built-in node two executors, adds an offline permanent agent `linux-agent-1` with the labels `linux docker`, adds the list view `orders` and schedules the first build of `orders-etl`.

Folders, pipeline jobs, multibranch projects, organisation folders and git remotes need plugins the image does not ship. The plugin's unit tests cover them with JSON and `config.xml` shapes from those plugins.

`plugins/jenkins/live_test.go` runs the plugin's tools against this fixture: start it with `docker compose up -d --wait` and run `JENKINS_E2E_URL=http://127.0.0.1:<port> GOWORK=off go test -run TestLiveTools .` in `plugins/jenkins`.
