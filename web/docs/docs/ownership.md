---
title: Assign ownership across the catalog
description: Create teams, make them owners of the assets they look after and check how much of the catalog has an owner, so every asset has someone people can ask.
---

import Tabs from '@theme/Tabs';
import TabItem from '@theme/TabItem';
import { Steps, Step } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Assign ownership across the catalog

Give every asset an owner, so anyone who finds it in the catalog knows who to ask and the right people hear when it changes. An owner is a person or a [team](Configure/access-control.md#teams), and a team is the better choice for most assets because it outlasts any one person.

## Before you start

- You can manage teams (`teams:manage`) and assets (`assets:manage`). See [users, roles and access](Configure/access-control.md).
- The people who'll own assets have signed in to Marmot at least once, so you can find them.

## How it works

Owners are shown on each [asset's page](assets.md) and, on the lineage graph, under **Who to ask**. Owners receive a [notification](Notifications/index.md#owned-and-followed-assets) when an asset they own changes, its lineage changes or it's deleted, and a team owner passes them to every member.

A team carries no roles, so making a team an owner doesn't change what its members can see or do.

## Assign owners

<Steps>
<Step title="Create a team for each group that answers questions">

Create one team for each group people go to with questions, such as Finance or Data Platform:

<Tabs groupId="method" queryString>
  <TabItem value="ui" label="UI" default>

1. Open **Settings → Teams** and select **Create team**.
2. Enter a **Name**, such as `Finance`.
3. Optional: in **Description**, say what the team owns and where to reach it.
4. Select **Add members**, find each person under **Find people** and select **Add**.
5. Select **Create team**.

The form for a Finance team:

<ThemedImg
  lightSrc="/img/ownership-create-team-light.png"
  darkSrc="/img/ownership-create-team-dark.png"
  alt="Create team filled in with the name Finance, a description saying it owns seller fees, payouts and revenue reporting, and Amara Okafor and Leo Martin as members"
  size="panel"
/>

  </TabItem>
  <TabItem value="terraform" label="Terraform">

```hcl
resource "marmot_team" "finance" {
  name        = "Finance"
  description = "Owns seller fees, payouts and revenue reporting."
}
```

Add the members in the UI or through single sign-on.

  </TabItem>
</Tabs>

If you use single sign-on, a team's membership can follow a group in your identity provider instead. See [teams](Configure/access-control.md#teams) and [single sign-on](Configure/Authentication/index.md#manage-sign-in-in-settings).

</Step>
<Step title="Check that everyone is on a team">

Open **Settings → Teams**. When some members belong to no team, the page says **Some members belong to no team**; select **See who** for the list, and add each person to a team. Members without a team get no team notifications.

</Step>
<Step title="Add a team as owner of each asset">

Open the asset, for example from **Discover**, and add the team that looks after it:

1. Next to **Owners**, select **Add owner**.
2. Type part of the team's name.
3. Select **Add** next to the team.

Adding the Payments team to the `payouts` table:

<ThemedImg
  lightSrc="/img/ownership-add-owner-light.png"
  darkSrc="/img/ownership-add-owner-dark.png"
  alt="The payouts table with Add owner open, the search pay and the Payments team listed with an Add button"
  size="panel"
/>

Owners are set one asset at a time. Start with the assets people use most: the most viewed assets on [Insights](insights.md) and the tables at the end of your lineage, such as the models dashboards read from.

</Step>
<Step title="Set owners on assets you create">

An asset you add with **New asset** on **Discover** lists you under **Owners**; add the team that keeps it before you select **Create asset**. See [add an asset manually](assets.md#add-an-asset-manually).

Automation that creates assets sets their owners in the same call with `owners`, a list of people and teams by ID. A team's ID is in the output of `marmot teams list`. This creates a spreadsheet asset owned by a team:

```bash
curl -X POST https://marmot.example.com/api/v1/assets/ \
  -H "X-API-Key: ${MARMOT_API_KEY}" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "seller_fee_overrides",
    "type": "Spreadsheet",
    "providers": ["Google Sheets"],
    "owners": [{ "type": "team", "id": "<team-id>" }]
  }'
```

`PUT /api/v1/assets/by-mrn` takes the same `owners`, but applies them only when it creates the asset. See the [API](Populating/API.md).

</Step>
<Step title="Optional: assign owners with an assistant">

An assistant connected to the [MCP server](MCP/index.md) with `assets:manage` can change an asset's owners with `update_entity`, naming the team. It shows a preview of each change and makes it only when you approve, which helps when you're working through a list of assets.

</Step>
</Steps>

## Check that it worked

On **Insights**, **Owned** shows the share of assets that have at least one owner. On **Settings → Teams**, the **Owned assets** column counts each team's assets.

To see what one team owns, filter **Discover** by that team under **Owner**.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| No **Add owner** on an asset | Your role lacks `assets:manage`. Ask an admin; see [users, roles and access](Configure/access-control.md). |
| A person or team doesn't appear in **Add owner** | Check the spelling. A person appears once they've signed in, and a team once it's created. |
| **Top owners by assets** on **Insights** doesn't match the owners you added | That panel counts the owner names plugins record in asset metadata, in the fields set by `metrics.owner_metadata_fields`. **Owned** counts the owners you add. |
| `Owner team not found` or `Owner ID must be a valid ID` from the API | Use the team's ID, not its name. `marmot teams list` shows it. |
| A team member gets no notifications for an owned asset | Check their choices under **Account → Notifications**; see [notifications](Notifications/index.md). |

## Next steps

- [Notifications](Notifications/index.md): what owners hear about, and team webhooks for Slack or Discord.
- [Users, roles and access](Configure/access-control.md): teams, roles and permissions.
- [Insights](insights.md): watch the share of owned assets over time.
