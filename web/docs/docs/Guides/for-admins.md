---
title: Get started as an admin
description: Sign in to a new open source Marmot, add teams and people, decide on roles, connect the first source and check Settings for anything that needs attention.
---

import { Steps, Step } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Get started as an admin

Get a new Marmot ready: people sign in with the right roles, teams own assets and the first source is in the catalog. On Marmot Cloud, people and sign-in work differently; start from [Marmot Cloud](../Cloud/getting-started.md) instead.

## Before you start

- Marmot is running, from the [quick start](../quick-start.md) or a [self-hosted install](../Deploy/index.md).
- `server.root_url` is set to the address people use, such as `https://marmot.example.com`, if you plan to use single sign-on. See the [configuration reference](../Configure/index.md).

<Steps>
  <Step title="Sign in and replace the shared admin">

If you haven't yet, choose the password of `admin` through the link from [`marmot setup-link`](../cli.md#marmot-setup-link). Then add a named admin account for yourself and stop using the shared one; see [members](../Configure/access-control.md#members).

  </Step>
  <Step title="Create teams">

A team owns assets and data products and receives their notifications. It grants no access. Under **Settings → Teams**, select **Create team** and add its **Members**, such as "Analytics Engineering". See [teams](../Configure/access-control.md#teams).

  </Step>
  <Step title="Add people">

Under **Settings → Members**, select **Add member** and choose **Invite by email** or **Create an account**. Or set up [single sign-on](../Configure/Authentication/index.md): it creates each account at first sign-in and can map groups to teams and roles.

  </Step>
  <Step title="Decide on roles">

Two roles ship with Marmot: `admin` has every permission and `user` is read-only. A new member gets the **Default role**, `user` unless you change it under **Settings → Authentication**. Create a role under **Settings → Roles** for anything in between, such as data owners who need `assets:manage` to describe assets. See [roles](../Configure/access-control.md#roles).

  </Step>
  <Step title="Connect the first source">

Open **Plugins**, pick your system under **Add a source** and run the pipeline. [Catalog your first data source](../first-source.md) walks through the form, and [pipelines](../Populating/Pipelines.md) covers schedules and other ways to create one.

  </Step>
  <Step title="Check Home">

**Home** shows **Set up your catalog**, a checklist of what's left, such as connecting an AI client or inviting your team:

<ThemedImg
  lightSrc="/img/guide-home-checklist-light.png"
  darkSrc="/img/guide-home-checklist-dark.png"
  alt="Home for an admin, with Set up your catalog at 3 of 5 steps done: Connect a source, Add context and Invite your team are done, and Connect an AI client and Run a query are still to do"
  size="window"
/>

  </Step>
  <Step title="Check Settings">

**Settings** opens on **Overview**, where **Needs attention** lists failed pipelines and setup gaps such as single sign-on that isn't configured:

<ThemedImg
  lightSrc="/img/guide-settings-overview-light.png"
  darkSrc="/img/guide-settings-overview-dark.png"
  alt="The Settings overview, with four failed pipelines and Single sign-on is not configured under Needs attention, then the Access group with Members, Teams, Service accounts and Roles"
  size="window"
/>

  </Step>
</Steps>

When **Set up your catalog** shows **Connect a source** and **Invite your team** as done, people can sign in and find your first source on **Discover**.

## Next steps

- [Users, roles and access](../Configure/access-control.md): permissions, service accounts and locking an instance down.
- [Connect an AI client](../MCP/connect-a-client.md): add Marmot to Claude, Cursor, VS Code or Codex, and allow hosted clients.
- [Get started as a data owner](for-data-owners.md): what to hand to the people who own the data.
