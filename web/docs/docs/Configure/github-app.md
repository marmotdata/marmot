---
sidebar_position: 11
title: GitHub App
---

# Connect pipelines to GitHub with a GitHub App

A GitHub App lets GitHub pipelines use **Connect to GitHub** instead of an access token. Marmot holds the App's private key and gives each run a one-hour token for the repositories the person connecting chose. Marmot connects out to GitHub, and GitHub never needs to reach Marmot.

The App Marmot creates has read-only access to repository contents, metadata, issues and pull requests. That covers cataloging repositories. A feature that changes repositories, such as opening pull requests, needs write access, which an owner of the App grants on GitHub.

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

## Grant write access

Marmot uses write access only for a pipeline whose connection was allowed to make changes. Every other pipeline keeps a read-only token.

| Permission | Read and write access lets Marmot |
| --- | --- |
| **Contents** and **Pull requests** | Open, update and merge pull requests. Every change needs these two. |
| **Issues** | Open, label, assign and comment on issues. |
| **Actions** | Rerun, cancel and start workflow runs. **Read-only** is enough to list and read runs; it also lets the token download run logs, which the plugin never reads. |

**Issues** and **Actions** are optional: Marmot asks for them only when the installation holds them, so an App without them keeps the pull request changes. When the App lacks **Contents** or **Pull requests**, Marmot refuses the change and says which permissions are missing. To grant permissions:

1. On GitHub, open the settings of the account that owns the App: your own **Settings**, or the organisation's **Settings**.
2. Select **Developer settings**, then **GitHub Apps**, then **Edit** next to the App. **Settings → Integrations** in Marmot links to this list.
3. Select **Permissions & events**.
4. Under **Repository permissions**, set each permission the pipelines need to **Read and write**, then select **Save changes**.

GitHub then asks the owner of each account the App is installed on to accept the new permissions, by email and on the installation's settings page. Until an account accepts, Marmot can't make changes in that account's repositories and says so. The App keeps its read access in the meantime.

An App created with write access before Marmot asked for read-only keeps working as it is. Marmot doesn't lower its permissions. To make it read-only, set **Contents**, **Pull requests**, **Issues** and **Actions** back to **Read-only** or **No access** in **Permissions & events**.

## Check that it worked

Run the pipeline. It catalogs the repositories you chose. When a feature needs write access, it either works or fails with a message that names the missing permissions.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `The GitHub App <name> has read-only access, and making changes needs read and write access to Contents and Pull requests.` | Grant write access, as described in the section on granting write access. |
| `The GitHub App <name> has read and write access, but its installation on <account> has not accepted write access to Contents and Pull requests yet.` | The owner of that account accepts the new permissions on the installation's settings page on GitHub. |
| `some repositories are no longer available to the GitHub App; connect to GitHub again` | The repositories were removed from the installation's **Repository access**. Add them back, or connect to GitHub again. |
| `the GitHub App is no longer installed or no longer grants access; connect to GitHub again` | Install the App on the account again, then connect to GitHub again. |

## Next steps

- [Create a pipeline in the UI](../Populating/UI.md)
- [Configuration reference](./index.md)
