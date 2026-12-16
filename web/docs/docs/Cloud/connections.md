---
title: Connections
description: Sign Marmot in to GitHub, Notion, Google, Slack, Discord, Linear, Atlassian or GitLab once, and use that account in any pipeline instead of an access token.
---

import { ThemedImg } from '@site/src/components/ThemedImg';
import { TipBox } from '@site/src/components/Steps';

# Connections

A connection is an account Marmot signs in to once, through the provider's own sign-in, and then uses in any [pipeline](pipelines.md) for that provider. Nobody pastes or renews an access token: Marmot keeps the connection's tokens fresh and gives each run a current one. Marmot asks each provider for read access only, apart from Slack and Discord, where it can also post the [Tasks notifications](Tasks/chat.md) you choose to send there.

Connections are available for GitHub, Notion, Google (Drive), Slack, Discord, Linear, Atlassian and GitLab. Marmot always makes the connection: it calls the provider, and the provider never calls into your instance apart from returning you after sign-in.

## Before you start

- Your role holds `ingestion:manage`.
- Setting up your own app for a provider also needs `user:manage`, because it changes how every connection to that provider signs in.

## Connect an account

1. Open **Settings → Connections** and select **Add connection**.
2. Choose the provider.
3. Select **Connect account** and sign in at the provider, choosing the workspace or organisation Marmot should read.
4. Approve the access Marmot asks for. The provider returns you to Marmot, which lists the new connection.

You can also connect while creating a pipeline: on the **Connect** step, choose **Sign in with** the provider instead of **Access token**. Either way, the account is then offered to every pipeline for that provider.

Marmot's own app for a provider is the default way to sign in. When a provider shows **Set up your own app first**, or your organisation wants to hold its own keys, set up your own app.

## Use your own app

Your own app replaces Marmot's for that provider, so the keys are yours and appear in your provider's admin console under your name. Once it's set up, Marmot's app is no longer used for that provider.

1. Open **Settings → Connections** and select the provider.
2. Under **Use your own app**, select the **Open** link, such as **Open Slack**, and create an OAuth app there.
3. Copy the **Callback URL** into the app. It's your instance's address followed by `/api/v1/connections/oauth/callback`.
4. Give the app the **Scopes** listed. They're read scopes, apart from posting in Slack and Discord.
5. Paste the app's **Client ID** and **Client secret** into Marmot.
6. For Slack, optional: paste an **App-level token** (`xapp-`) with the `connections:write` scope, which Tasks notifications use. For Discord, paste the **Bot token** from the application's Bot page.
7. Select **Save app**, then connect an account as before.

For a self-managed GitLab, Marmot first asks for its address. GitHub uses a GitHub App instead of an OAuth app; **Use your own app** creates one on GitHub for you. See [GitHub App](../Configure/github-app.md) for what it can access.

Your own Slack app's steps:

<ThemedImg
  lightSrc="/img/cloud-connection-own-app-light.png"
  darkSrc="/img/cloud-connection-own-app-dark.png"
  alt="Use your own app for Slack, with four steps: open Slack to create an OAuth app, add the callback URL https://kelp.marmotdata.cloud/api/v1/connections/oauth/callback, give it the listed scopes, and paste the client ID, client secret and an optional app-level token"
  size="panel"
/>

<TipBox variant="warning" title="Removing an app disconnects its accounts">
**Remove app** stops every connection made through that app from renewing its tokens. Their pipelines fail until each account is connected again.
</TipBox>

## Manage connections

Selecting a provider under **Settings → Connections** lists its accounts, who connected each one, when it was last used and which pipelines use it under **Used by**.

- **Reconnect** an account marked **Needs reconnecting**. The provider stopped accepting it, usually because someone revoked Marmot's access there or the account lost its permissions, and its pipelines fail until it's reconnected.
- **Remove connection** signs Marmot out of the account. Marmot refuses while a pipeline uses it: move those pipelines to another connection or an access token first.

## Check that it worked

Open a pipeline that uses the connection and select **Run now**. On [the pipeline's page](../Populating/runs.md), the run succeeds and the connection's **Last used** time updates.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| **Set up your own app first** on a provider | Marmot's app isn't offered for it. Set up your own app. |
| "Connecting did not finish. Try again." | The sign-in was cancelled or the provider refused it. Check that the account can approve apps in that workspace, then try again. |
| **Needs reconnecting** | Select **Reconnect** and sign in again. |
| "Sources still use this connection." | Move the pipelines in **Used by** to another connection or a token, then remove it. |
| A pipeline can't see some repositories, pages or channels | The connected account can't see them, or for GitHub the App isn't installed on them. Grant access in the provider and run the pipeline again. |

## Next steps

- [Pipelines on Marmot Cloud](pipelines.md): how pipelines authenticate without stored credentials.
- [Tasks in Discord or Slack](Tasks/chat.md): send approvals and results to a chat channel.
- [Secret stores](secret-stores.md): read passwords and keys from your own secret manager.
