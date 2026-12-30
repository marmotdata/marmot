---
sidebar_position: 11
title: GitHub App
---

# Connect pipelines to GitHub with a GitHub App

A GitHub App lets GitHub pipelines use **Connect to GitHub** instead of an access token. Marmot holds the App's private key and reads only the repositories the person connecting chose. Marmot connects out to GitHub, and GitHub never needs to reach Marmot.

The App Marmot creates has read-only access to repository contents, metadata, issues, pull requests, checks, commit statuses and workflow runs. That covers cataloging repositories and letting people and agents read them live. A pipeline connected in the UI only reads: to let a pipeline's tools change repositories, give it an access token instead of a connection.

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

To use an App you already have, open **Use an existing GitHub App** and enter its App ID, client ID, a client secret and its private key. The App needs read access to Contents, Issues, Metadata and Pull requests, and the callback URL shown under the form. For tools that read checks and workflow runs, give it read access to Actions, Checks and Commit statuses too.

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

## Let people and agents read repositories

1. In the pipeline's form, or later on its **Tools** tab, switch on **Let people and agents read live data through this source**.
   Live data is what GitHub holds now, such as a file as it is today, rather than what the last run cataloged.
2. Tick the private repositories tools may read, or select **Choose all**. None is ticked to begin with. Public repositories in the connection can be read without choosing them.

Everyone who can use tools in Marmot can then read the repositories you chose, whatever they may see on GitHub, and the files go to the AI model in use. Connecting again never adds a repository to the choice.

Each question gets a token of its own, for one repository, which Marmot ends with the answer. Before a private repository is read, Marmot checks with GitHub that the person who connected can still read it, and remembers a yes for 5 minutes.

### Allow more on an App you already have

An App made before Marmot asked for checks, commit statuses and workflow runs still reads files and pull requests. A pull request then comes without its checks and commit statuses, and the answer says so. Workflow runs can't be read. To add them:

1. On GitHub, open the App's settings and select **Permissions & events**.
2. Under **Repository permissions**, give **Actions**, **Checks** and **Commit statuses** read-only access, then save.
3. GitHub asks the owner of each account the App is installed on to accept. Until they do, everything else keeps working.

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
| `Tools cannot use the GitHub connection of pipeline "…" as it is` | The pipeline was connected before Marmot noted who connected it, or the connection no longer works. Edit the pipeline and connect to GitHub again. Runs keep working meanwhile. |
| `… can no longer read "…"` | Whoever connected lost access to that repository on GitHub. Someone who can read it connects to GitHub again. |
| `This leaves out checks and commit statuses, …` | The pull request was read without them. [Allow them on the App](#allow-more-on-an-app-you-already-have). |
| `The GitHub App of pipeline "…" may not read …` | [Allow it on the App](#allow-more-on-an-app-you-already-have). |
| `GitHub takes no more requests for pipeline "…" for now` | GitHub limits how often an App may ask. Ask again at the time the message gives. |
| `GitHub did not answer for pipeline "…"` | GitHub is down or cannot be reached from Marmot. Try again in a moment. |

## Next steps

- [Create a pipeline in the UI](../Populating/UI.md)
- [Configuration reference](./index.md)
