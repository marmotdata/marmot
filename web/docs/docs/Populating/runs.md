---
title: Read pipeline runs
description: See how a pipeline is doing, open a run to find out why it failed and what it changed, and download its log.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Read pipeline runs

Every time a [pipeline](Pipelines.md) runs, Marmot records the outcome, how long it took, what it changed in the catalog and the plugin's log. Use them to check a new pipeline worked and to find out why one failed.

## Before you start

- The pipeline exists, created [in the UI](UI.md), with [Terraform](Terraform.md) or by the [Kubernetes operator](Operator.md).
- Your role can see pipelines. Seeing a failed run's full error needs `ingestion:manage`.

## Open a pipeline

On **Plugins**, each pipeline's row shows its last run and a square for each recent run, red where one failed. Select the pipeline's name to open its page:

<ThemedImg
  lightSrc="/img/pipeline-page-light.png"
  darkSrc="/img/pipeline-page-dark.png"
  alt="The caches pipeline page: an 86% success rate over 7 runs in the last 30 days, the average duration, last successful run and next run, then the runs table with one failed run on Dec 13, and the pipeline's settings"
  size="window"
/>

The figures at the top cover the last 30 days. **Next run** appears only while the pipeline has a schedule that isn't paused. The **Runs** table lists every run, newest first, and the status filter narrows it to failed, running or cancelled runs.

**Run now** starts a run straight away, and **Edit pipeline** changes its settings or schedule. To stop it running for a while, pause the schedule rather than deleting the pipeline, so its run history stays.

A pipeline runs once at a time. While a run is going, **Run now** tells you so, and a scheduled run is skipped until its next time. When you stop or restart Marmot, a run that is writing to the catalog gets seven seconds to finish. If it doesn't, or was still reading its source, it is marked as failed and says that the server was stopped, and the pipeline can run again at once. A run that has not started waits until Marmot is back. After a crash, the pipeline still counts as running for up to six minutes. Cancel a run that hangs, as it holds up the ones after it.

Stop a run of `marmot ingest` with Ctrl-C and it reads **Cancelled** straight away. If it is cut off without warning, such as by a cancelled CI job or a closed laptop, it reads **Running** for another 15 minutes, then **Failed** with "Marmot heard nothing more from the machine that ran this, so it was probably stopped. Run it again." You can run it again at once. Once the stopped one reads **Failed**, the next run puts right what it left half done.

Marmot can't tell when a `marmot ingest` older than this release is cut off, so such a run goes on reading **Running** until it's cancelled. Whoever started a run or an administrator can cancel it, with the run ID from **More details**:

```bash
curl -X POST "$MARMOT_HOST/api/v1/ingestion/runs/<run-id>/cancel" -H "X-API-Key: $MARMOT_API_KEY"
```

For a run that isn't in the **Runs** table, take the ID from `GET /api/v1/runs?statuses=running` and send it to `/api/v1/runs/<id>/cancel`.

## Open a run

Select a run in the **Runs** table to open it:

<ThemedImg
  lightSrc="/img/run-drawer-light.png"
  darkSrc="/img/run-drawer-dark.png"
  alt="A failed scheduled run of caches on Dec 13, with the error dial tcp 10.0.4.12:6379: i/o timeout, the phases from Queued to Finished and the counts of assets added, changed and removed"
  size="panel"
/>

A run shows:

- **The outcome and error**: a failed run shows the error the plugin reported, such as a timeout reaching the source.
- **Warnings**: a run that succeeded without reading everything says which part it couldn't read and why.
- **Phases**: when the run was queued, picked up, started, connecting, extracting, writing and finished, and how long each took. A failed or cancelled run marks the phase it stopped in. Runs from the CLI and older runs record only when they started and finished.
- **Assets added, changed and removed**: how the run changed the catalog. **What it changed** lists the assets themselves.
- **The log**: the end of the plugin's log. **Download full log** saves all of it.
- **More details**: the run ID, the plugin's own run ID, the worker that ran it and the settings it ran with.

A run that changed nothing reports 0 for each count. Marmot compares what the plugin found with what the catalog already holds, so an unchanged asset, lineage edge or documentation page doesn't count as changed.

## When part of a source can't be read

A plugin can read most of a source while one part is out of reach, such as a server that is off or a list the token has no permission for. The run then reads **Succeeded with a warning**. Marmot updates what the plugin read and keeps what earlier runs found in the other part, with its links and documentation.

What Marmot kept stays until a run can read that part again. That run updates the assets that are still there and removes the ones that are gone. When the part is gone for good:

- **Remove it from the source**, such as a retired node from its cluster. The next run no longer finds it and removes its assets.
- **Delete the assets in Marmot** when you can't change the source. Later runs that can't read the part don't bring them back.

A run that can read nothing at all fails, and so does one of a plugin that doesn't tell its parts apart. A failed run removes nothing.

### When a run finds nothing at all

A source may let a login connect but show it nothing. A run that finds nothing, or a database with nothing in it, still succeeds, with a warning that says so. Check that the login may list what is there, and that the pipeline's filter doesn't leave everything out. A connection test says the same before you create the pipeline. If the source is empty, there is nothing to do.

### When a run finds nothing where there was something

Some plugins can't tell a list they weren't allowed to read from an empty one. So a run may find a container, such as a database, but none of what it held before. Marmot then keeps those assets, and the run reads **Succeeded with a warning**. The warning names the container and how many assets Marmot kept. A run that finds nothing at all keeps everything the pipeline found before, its links, documents and glossary terms too, whichever plugin it uses. If all it finds is something that people closed since, it removes that with what was in it, and keeps the rest.

- **If the assets are still in the source**, check that the login may still list them. The next run that can read them carries on with the same assets.
- **If they are gone from the source**, delete them in Marmot. To remove many at once, delete the container: the next run removes what was in it, and adds the container again if it is still in the source, without the descriptions and owners people gave it.

### When a run finds nothing of one type

A login can lose the right to one type of thing and still see the rest, such as boards but no cards. When a run finds none of a type that the pipeline had two or more of, Marmot keeps those assets and what was in them. The run reads **Succeeded with a warning**, which names the types and how many assets of each it kept. This holds for every plugin, on every run, until you do one of these:

- **If the assets are still in the source**, give the login the right to list them. The next run carries on with the same assets.
- **If they are gone from the source**, choose **Remove them** beside the warning, on the pipeline's page or on its latest run. Marmot asks once, with the types and how many there are, then removes only those. You need `ingestion:manage` and `assets:manage`.
- **If the pipeline shouldn't read them any more**, switch the type off in the pipeline's settings, or leave the assets out with its filter. The next run removes them. A new login, a page size or a timeout doesn't count as such a change.

From the CLI, name the run by its ID:

```bash
marmot runs remove-missing <run-id>
```

The run then shows who removed them. If a later run has looked again, or is looking now, nothing is removed: see what the latest run says. An asset that a run finds again comes back.

The last asset of a type is removed as usual, as is everything in a container that is gone itself.

### What a run removes as usual

Assets that you leave out with the pipeline's filter are removed as usual. If the filter leaves out a container but not what is in it, contents that people closed in the source can stay until a run reads everything again.

A service may also hide what a login may no longer see, without saying so. Marmot then takes it as gone and removes the asset.

## What people wrote on an asset that is removed

An asset leaves Marmot when its source no longer sends it, or when somebody deletes its pipeline, whether or not people wrote on it. The descriptions, owners, tags, terms, pages and column notes they added, the lines about it they turned off and that it isn't about people are put away with it, for as long as it takes, and come back when the pipeline sends the asset again. A run that put any away warns how many. Facts and notes about the asset stay in the catalog, marked for a check.

- **Another pipeline that sends the same asset** creates it with its tags, terms and column marks, such as personal data. It gets the tag `sensitive` if a description or column note said so, and the run and the asset say why it is there. The rest waits for the first pipeline, or for an administrator to [give it back](../cli.md#marmot-put-away). A scheduled pipeline counts as the first after you rename it, and so does a new one with the same name and plugin.
- **An asset you create yourself under the same MRN**, with the API or Terraform, is protected from the start if the removed one was marked as sensitive. It gets the tag `sensitive`, or the personal data mark on the columns it has. What people wrote waits for the pipeline.
- **The tag `sensitive` that Marmot put on** stays off that asset once you take it off on the asset's page, until somebody writes something new that puts it on again.
- **An asset that got another name in the source** is a new asset. An administrator can [put what people wrote on it](../cli.md#marmot-put-away).
- **A name that is used again**, such as a new repository under an old name, gets what people wrote on the old one. If the old one had another name when it left, the new one gets only its tags, terms and column marks.
- **An asset that OpenLineage events also mention** stays when its pipeline stops sending it, with everything people wrote on it.
- **A document sent again with the same `source`** while the asset was away stays, with the old text below it.
- **To keep an asset on purpose**, send it once yourself with [`PUT /api/v1/assets/by-mrn`](API.md#create-or-update-an-asset-by-mrn). It then stays in Marmot, also when its source restricts it, until you delete it.

Whoever may edit a pipeline can put away what people wrote by leaving assets out with its filter, or bring it back by pointing the pipeline at another source that holds the same names. Nothing is lost either way.

## Find runs from the terminal

The CLI lists runs with the same filters:

```bash
marmot runs list --pipelines caches --statuses failed
```

`marmot runs get <run-id>` shows one run, and `marmot runs entities <run-id>` lists what it changed. See the [CLI reference](../cli.md#marmot-runs).

## Troubleshooting

| What you see | What to do |
| --- | --- |
| Host names and addresses in an error read `[redacted]` | The pipeline's settings are hidden from your role. Someone with `ingestion:manage` sees the full error. |
| A timeout or refused connection | The Marmot server can't reach the source. Check the host, port and firewall, or run the plugin [from the CLI](CLI.md) or the [operator](Operator.md) on a network that can reach it. |
| The run succeeded but assets are missing | The plugin's include and exclude filters leave them out, or its credentials can't see them. **Test connection** under **Edit pipeline** lists what it can see. |
| No **Next run** on the pipeline page | The schedule is paused or the pipeline has none. Turn on **Run on a schedule** under **Edit pipeline**. |

## Next steps

- [Pipelines](Pipelines.md): how pipelines run, their credentials and schedules.
- [Notifications](../Notifications/index.md): hear when a pipeline you started fails, and when it works again.
- [Plugin registry](https://plugins.marmotdata.io): the options for each plugin.
