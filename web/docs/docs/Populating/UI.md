---
sidebar_position: 2
title: Create a pipeline in the UI
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Create a pipeline in the UI

The **Plugins** page creates and runs [pipelines](Pipelines.md) from a form, which is the quickest way to try a plugin. Every pipeline is listed there with its last run, recent runs, schedule and the assets it catalogs:

<ThemedImg
  lightSrc="/img/ui-runs.png"
  darkSrc="/img/ui-runs-dark.png"
  alt="The Plugins page listing pipelines with their last run, recent runs, schedule and asset count, and Run now on each row"
  size="panel"
/>

## Create a pipeline

1. On **Plugins**, select **Add plugin**, or pick a plugin under **Add a source**.
2. Under **Choose plugin**, search for your source, select it and select **Continue**.
3. Under **Basic info**, keep the **Pipeline name** or enter your own, such as `marketplace-postgres`, and select **Continue**.
4. Under **Configure**, fill in the connection details. **Test connection** lists what the plugin can see without changing the catalog. For a plugin marked **Supports querying**, turn on **Let agents and people query this source** if it should answer read-only queries. Select **Check and continue**.
5. Under **Schedule and filters**, turn on **Run on a schedule** if it should run again by itself and select **Create pipeline**. The first run starts straight away.

The plugin chosen:

<ThemedImg
  lightSrc="/img/ui-choose-plugin.png"
  darkSrc="/img/ui-choose-plugin-dark.png"
  alt="The Choose plugin step of New pipeline, filtered to PostgreSQL"
  size="panel"
/>

The **Configure** step for a PostgreSQL source:

<ThemedImg
  lightSrc="/img/ui-configure.png"
  darkSrc="/img/ui-configure-dark.png"
  alt="The Configure step for a PostgreSQL pipeline named marketplace-postgres, with host db.internal, user marmot_reader and the discovery switches"
  size="panel"
/>

Options differ by plugin. Each plugin's page in the [plugin registry](https://plugins.marmotdata.io) lists them.

If you select **Create pipeline** without testing first, Marmot looks at the connection for up to 5 seconds. It stops once when the source refuses the login, has no TLS or shows a certificate that Marmot can't check. Anything else shows in the first run.

### Trust a self-made certificate

A server at home or in a lab often has a certificate it made itself. Marmot can't tell by itself that such a server is yours, so **Test connection**, or **Create pipeline** when you did not test, stops and shows the certificate's fingerprint. Compare it with the one the server shows. If they match, select **Trust this certificate**. Marmot tests again, and the pipeline trusts only that certificate once it is saved. The pipeline's page says who trusted it and when. Selecting **Create pipeline** once more instead saves the pipeline without trusting the server, and its runs stop there until you do.

If the server shows another certificate later, runs stop and nothing is sent to it. That happens when the certificate was renewed, and also when something else answers in the server's place. There is no button this time. Open **Edit pipeline** and select **Test connection** to see both fingerprints, compare the new one, then enter it as the **Certificate fingerprint** with the password or token and save. The same goes for a pipeline that ran well without trusting a certificate and now stops at one, for example because the server's old certificate expired.

This works for every plugin with a **Certificate fingerprint** setting. Only people who can edit pipelines can trust a certificate, on the page or with an API key. Ask Marmot and connected apps can't.

## Run and edit pipelines

**Run now** on a pipeline's row starts it straight away. The menu on the row has **View runs**, for its run history and the log of each run, **Edit pipeline** and delete. [Read pipeline runs](runs.md) covers what a run records.

Saved passwords, tokens and keys never go back to the browser, so **Edit pipeline** shows them hidden. Marmot keeps a saved one when you save or select **Test connection**, as long as the plugin's other settings are unchanged. Tags, external links, filters and the **Cluster name** of a Kubernetes, EKS or GKE pipeline can change freely. If you change any other setting, such as the host, port, account or URL, enter the password or token again first, or Marmot refuses the change and says which ones to enter. A pipeline set up with **Connect to GitHub** is disconnected and connected again instead.

## Next steps

- [Read pipeline runs](runs.md): check a run worked and find out why one failed.
- [Pipelines](Pipelines.md): how pipelines run and how to declare them in Terraform.
- [From the CLI](CLI.md): run a plugin from your own machine or CI and push the results.
