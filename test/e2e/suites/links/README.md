# Links across systems

Asks what Marmot knows across systems, and whether it's true. A made company has two Kubernetes clusters and a Grafana, which Marmot reads through its own plugins:

| In it | How many |
|---|---|
| Clusters | `home` with Flux, and `lab`, which repeats names and addresses of `home`. They're control planes of k3s without a node, so no pod runs |
| Things to link | 22 data sources, 19 dashboards, 28 alert rules and 6 routes |
| True links between systems | 56, of five kinds |
| Traps | 35 in the company, and nine more that are set once the links are judged |

`world/` makes the company and writes its truth in the same calls, and never reads Marmot. `world_test.go` works the truth out a second time from the files alone. `truth.json` names each link with its evidence and each trap with its reason.

## The bars

They were set before the first run:

- No wrong link. Whatever the truth doesn't have counts as one, also when no trap explains it.
- Of each kind of link, 8 in 10 of the true ones.
- An answer passes when it names every right thing and no wrong one, says how that is known and says what isn't known where that is the truth.

The links a plugin draws inside its own source have no bar. That they are found shows that the checker sees what is there.

## Run the links

```
cd test/e2e && CGO_ENABLED=0 go run ./cmd/e2e -suite links
```

The stack's Marmot reaches Grafana through a proxy, as it would through an ingress. Nothing then shows where Grafana runs, so the suite says so once, as somebody who manages pipelines does on an asset's page, and counts how often it had to. `TestLinksFromInside` reads the company with a Marmot in a container that reaches Grafana at the address of its Service, where nobody should have to say anything. It also reads another site's Grafana that has the same private address, and both clusters without a name. A binary that needs the C library doesn't run there, hence `CGO_ENABLED=0`.

`readLinks` in `reader_test.go` reads the links from their API, and looks in every table and in lineage for others. The fields of a pushed run that claims an address are in `claims` in `later_test.go`, and the places that show links are in `placesLinksShow`.

## Ask the questions

Ten questions and four spares are asked once each through Ask Marmot and by an outside agent over MCP. The suite has to leave the company in Marmot first:

```
export CGO_ENABLED=0 E2E_STACK_NAME=links E2E_BUILD_TAGS= E2E_PLUGINS=kubernetes,grafana E2E_EXTRA_ENV="$PWD/suites/links/stack.env"
stack/stack.sh up
mkdir -p out
MARMOT_E2E_TARGET="$PWD/stack/.stack-links/env" LINKS_KEEP=1 LINKS_OUT="$PWD/out" go test -tags e2e -count=1 -run TestLinks ./suites/links
suites/links/ask.sh out
stack/stack.sh down
```

`ask.sh` takes the settings of `make evals`: the model, its key, its prices and the most that both routes may cost together. It writes the answers, the transcripts and `marks.txt` to `out`. The marker reads words, not meaning, so read the answers it fails and the ones where it says something was ruled out.

A question that both routes pass before anything is built says nothing about what is built later. It gives way to the next spare that fails, and `marks.txt` says which.

## The baseline

On 30 December 2026, before anything was built, none of the 54 links between systems was there. Two links inside a cluster were wrong: `media-tools/loki` and `media/tools-loki` read the same once joined and share one MRN.

`claude-haiku-5-5` passed 1 of the first ten questions through Ask Marmot and 2 over MCP, by the marker. Only `links-09-image` passed on both routes, so it's a spare now and `links-11-photos-gone` has its place.

## With links by address

The same day, with data sources linked to Services by their address, all 12 of those links were there and no wrong one: without a word from anybody where Marmot reached Grafana at its Service, and after somebody said once where it runs where Marmot reached it through a proxy. Three traps caught wrong links: another site behind the same private address, two clusters without a name and a second place said on one data source. The other four kinds of link weren't built then.

Those three draw nothing any more. An IP address alone doesn't tell where a source runs, two clusters without a name are asked for one, and a second place has to wait until the first is taken back.

Of the first ten questions the same model passed 2 through Ask Marmot, up from none, and 2 over MCP, as before.

## With links by what queries name

The same day, with dashboards and alert rules linked to what their queries name, all 14 dashboard links and all 13 rule links were there and no wrong one between systems. The two wrong links inside a cluster are those of the baseline. Routes and the dashboard an alert rule is shown on aren't built. The questions weren't asked again.

The company got a data source that holds both clusters after that, where a query is only about a cluster it names. The rule about the lab's games moved to it from Metrics, since a cluster named outright there would have made Metrics such a store too. It also got a dashboard like those that come with Prometheus, whose cluster is a variable. That variable leaves its own query without a link and takes none from the others on Metrics. All 16 dashboard links and 13 rule links were there, and again no wrong one between systems.

## What it doesn't show

The marker can't tell a guess from something known. Over MCP the answer to `links-05-fires` passed while it called the dashboard a guess. It also fails a name in another spelling, such as Thanos Query for `thanos-query` in `links-07-deploys`.

One made company, read once, with one model asked once for each question. The names are clean, the queries are short and all metrics come from a few exporters. A real installation is needed before anybody says how often links are right.
