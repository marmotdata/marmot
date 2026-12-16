---
title: Set up Marmot Cloud for your company
description: The order to set up a new Marmot Cloud instance in, from single sign-on and the base role to connected sources, teams, invitations and agents.
---

import { Steps, Step } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Set up Marmot Cloud for your company

Take a Marmot Cloud instance from one cataloged source to a catalog your whole company signs in to, in an order where each step builds on the one before. Each step links the page that covers it in full. [Get started](getting-started.md) covers launching the instance and cataloging the first source.

## Before you start

- You have an instance and can sign in to it as an administrator. See [Get started](getting-started.md).
- You're an owner of your organisation in the [Marmot Cloud console](https://cloud.marmotdata.io), for the steps done there.

## How it works

Decide who can sign in and what they get before anyone arrives, then connect your sources, then invite people. Doing it in that order means nobody lands in an empty catalog or gets more access than you meant.

<Steps>
<Step title="Set the base role">

The base role is what everyone gets before you grant them anything, and it starts as `user`, which reads the whole catalog. If not everyone should read everything, lower it to `catalog.none` under **Settings → Authentication → New user defaults** before anyone else signs in, because a new base role only applies to people who haven't signed in yet. See [Set the base role](grant-access.md#set-the-base-role).

</Step>
<Step title="Connect single sign-on">

In the console, turn on **Use single sign-on** for your instance, connect your identity provider and map its groups to Marmot roles. Turn on **Create teams from groups** to keep Marmot teams in step with your directory. See [Set up single sign-on](single-sign-on.md).

</Step>
<Step title="Connect your cloud">

For BigQuery, Glue, S3, Blob Storage and other sources in Google Cloud, AWS or Azure, let pipelines sign in as themselves, so there's no key to create or rotate. Follow the guide for [Google Cloud](Guides/google.md), [AWS](Guides/aws.md) or [Azure](Guides/azure.md); [Grafana](Guides/grafana.md) and [Databricks](Guides/databricks.md) have guides of their own.

</Step>
<Step title="Connect SaaS sources">

For GitHub, Notion, Google Drive, Linear, Atlassian, GitLab, Slack and Discord, sign Marmot in once under **Settings → Connections** (`ingestion:manage`), and every pipeline for that provider uses the account instead of an access token. See [Connections](connections.md).

</Step>
<Step title="Add a secret store for the rest">

A source that still needs a password, such as a database, reads it from your own secret manager shortly before each run, so the password stays out of Marmot. Register the store under **Settings → Secret stores**. See [Secret stores](secret-stores.md).

</Step>
<Step title="Create teams and set owners">

Create a team for each group that owns data under **Settings → Teams**, unless single sign-on already creates them. Then add each team as an owner of the assets and [data products](../data-products.md) it answers for, with **Add owner** on the asset's page. Owners are who people ask, and they hear about changes. See [Assets](../assets.md#describe-an-asset).

</Step>
<Step title="Invite people">

With single sign-on and **Allow sign-up**, people can sign in without an invitation. To invite someone directly, open **Settings → Members**, select **Add member** and choose **Invite by email**. Marmot doesn't send the email: you get a link for each person to pass on, which works for 7 days.

Invitations for two people, joining the Analytics Engineering team:

<ThemedImg
  lightSrc="/img/cloud-setup-invite-light.png"
  darkSrc="/img/cloud-setup-invite-dark.png"
  alt="The Add member drawer on Invite by email, with two email addresses, the user role and the Analytics Engineering team, and the Create invitations button"
  size="dialog"
/>

Being in your organisation in the console is a separate thing: it lets someone manage instances and billing. See [Invite your team](members.md).

</Step>
<Step title="Connect agents">

Point Claude, Cursor or your own agent at `https://<instance>.marmotdata.cloud/api/v1/mcp`, where `<instance>` is your instance's name. A person's assistant signs in as them. An agent that runs on its own gets a [service account](service-accounts.md) with only the access it needs. See [MCP server](../MCP/index.md).

</Step>
<Step title="Optional: use your own domain">

On Scale or Enterprise, serve the instance on a hostname of your own, such as `marmot.example.com`, alongside its `marmotdata.cloud` address. See [Use your own domain](custom-domains.md).

</Step>
</Steps>

## Check that it worked

1. In a private window, sign in through single sign-on as someone who isn't an administrator.
2. As an administrator, find them under **Settings → Members**. Their roles and teams are what your mappings and base role produced.
3. As that person, open **Discover** and search for an asset from each source you connected. They should find exactly what their roles allow.

Testing as `admin` proves nothing, because it holds every role.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| A new member can read the whole catalog | They signed in before you lowered the base role. Change their roles under **Settings → Members**. |
| New members get the base role and no teams | The group claim isn't in the ID token. See [single sign-on troubleshooting](single-sign-on.md#troubleshooting). |
| A pipeline in your cloud fails to sign in | Check the trust you set up in your cloud against the guide's values, such as the issuer URL and the pipeline's subject. |
| A provider shows **Set up your own app first** under **Connections** | Set up your own app for that provider. See [Connections](connections.md). |

## Next steps

- [Roll out Marmot to your team](../rollout.md): start with one team and widen from there.
- [Grant and check access](grant-access.md): give a team or an agent a role on one data product or source.
- [Control who can query data](query-access.md): choose which sources answer queries and who can run them.
- [Tasks](Tasks/index.md): have Marmot answer a question on a schedule.
