---
sidebar_position: 11
title: GitHub App
---

# Connect pipelines to GitHub with a GitHub App

A GitHub App lets GitHub pipelines use **Connect to GitHub** instead of an access token. Marmot holds the App's private key and gives each run a one-hour token for the repositories the person connecting chose. Marmot connects out to GitHub, and GitHub never needs to reach Marmot.

The App Marmot creates has read-only access to repository contents, metadata, issues and pull requests. That covers cataloging repositories. A pipeline connected in the UI only reads: to let a pipeline's tools change repositories, give it an access token instead of a connection.

## Before you start

- `server.encryption_key` is set, because Marmot stores the App's private key encrypted. See the [configuration reference](./index.md).
- `server.root_url` is the address people use, served over HTTPS, because GitHub sends the new App's credentials back to it.
- You can manage pipelines in Marmot (`ingestion:manage`).
- You can create GitHub Apps on the GitHub account or organisation that will own the App.

## Create the App

1. Open **Settings → Integrations**.
2. Optional: under **GitHub organisation**, enter the organisation that should own the App. Leave it empty to create the App on your own GitHub account.
3. Select **Create GitHub App**. GitHub opens with the App's name and permissions filled in.
4. Select **Create GitHub App** on GitHub. GitHub sends you back to **Settings → Integrations**, which now shows the App.

To use an App you already have, open **Use an existing GitHub App** and enter its App ID, client ID, a client secret and its private key. The App needs read access to contents, issues, metadata and pull requests, and the callback URL shown under the form.

## Install the App

1. In **Settings → Integrations**, select **Install on GitHub**.
2. Choose the GitHub account or organisation whose repositories Marmot should read.
3. Under **Repository access**, choose **Only select repositories** and pick the repositories Marmot should read. GitHub preselects **All repositories**, which gives Marmot access to every repository the account has, including ones created later.
4. Select **Install**.

Repeat for each account. To change the repositories later, open the installation's settings on GitHub and edit **Repository access**.

## Connect a pipeline

1. Create or edit a GitHub pipeline.
2. Select **Connect to GitHub**, sign in to GitHub if asked and choose the account to connect.

The pipeline's token only reaches the repositories in the installation that you can access yourself on GitHub.

## Connections only read

**Connect to GitHub** in a pipeline's form always makes a read-only connection. Granting the App write access on GitHub doesn't change that, and neither does connecting again. If you gave the App write access for this, set those permissions back to **Read-only** or **No access** under **Permissions & events** on GitHub.

To let a pipeline's tools open pull requests, work on issues or rerun workflows, select **Use an access token** in the pipeline's form and enter a token with the rights those tools need. The [GitHub plugin's page](/docs/Plugins/GitHub) lists them.

## Check that it worked

Run the pipeline. It catalogs the repositories you chose.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `some repositories are no longer available to the GitHub App; connect to GitHub again` | The repositories were removed from the installation's **Repository access**. Add them back, or connect to GitHub again. |
| `the GitHub App is no longer installed or no longer grants access; connect to GitHub again` | Install the App on the account again, then connect to GitHub again. |

## Next steps

- [Create a pipeline in the UI](../Populating/UI.md)
- [Configuration reference](./index.md)
