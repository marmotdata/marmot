---
sidebar_position: 1
title: Users, roles and access
description: Who can sign in to open source Marmot, what each role grants, how members, service accounts and API keys work and how to check what someone can do.
---

import { ThemedImg } from '@site/src/components/ThemedImg';
import { TipBox } from '@site/src/components/Steps';

# Users, roles and access

In open source Marmot, what someone can do is decided by the roles they hold. A role is a named set of permissions, a permission is a `resource:action` pair such as `assets:view`, and a role applies across the whole instance.

That instance-wide scope is the thing to understand first: whoever holds `assets:view` reads every asset in the catalog, and there's no way to say "this team reads only these three tables". Per-resource grants are part of [Marmot Cloud](../Cloud/access-control.md).

Everything on this page is under **Settings**, in the **Access** group: **Members**, **Teams**, **Service accounts** and **Roles**. Managing members needs `users:manage`.

## The first password

There are 3 ways to set the password of `admin` in a new Marmot. It needs at least 8 characters.

**Before it starts.** Use this for any Marmot that other people can reach. In Docker, set `MARMOT_AUTH_ADMIN_PASSWORD`. In Kubernetes, [name a Secret](../Deploy/Helm.md#choose-the-password-beforehand). Or put the password in a file and set `auth.admin_password_file` to its path. Marmot takes the password when it starts, as long as `admin` has none and nobody else is an administrator, so you can also add it to a new Marmot later and restart. It also replaces the password `admin` that Marmot 0.16 and earlier started with, if nobody has changed it. A password that a person chose is never replaced.

**In the browser.** Open Marmot and choose the password. This works for the first 30 minutes after Marmot made its database, for whoever comes first, so don't put a new Marmot on the internet before it is set up. It ends as soon as there is a password or an administrator who came in through single sign-on. Restarting or upgrading Marmot doesn't start the time again. If single sign-on is set up, people can use that instead. At a public name over plain HTTP, or behind a proxy that passes on another host name over plain HTTP, Marmot asks for a link unless `server.root_url` is set.

**With a link.** After the 30 minutes, run [`marmot setup-link`](../cli.md#marmot-setup-link) where the server runs and open the link it prints. To have a new Marmot ask for a link from the start, set `auth.first_visitor_setup` to `false`.

## Members

Marmot starts with one account, `admin`. Once you've chosen [its password](#the-first-password) and you're in, add a named admin for yourself and stop using the shared one.

Under **Settings → Members**, select **Add member** and choose how to add people:

- **Invite by email** gives you a link for each person, which works for 7 days. Send it to them yourself; they set a password, or sign in with single sign-on, to accept. A lost link can be replaced from the member's menu, and the old one stops working.
- **Create an account** sets a username and a first password for them straight away. They choose their own password when they first sign in, as they do after you reset it.

People can also arrive through [single sign-on](Authentication/index.md), which creates their account at first sign-in.

<ThemedImg
  lightSrc="/img/oss-admin-users-light.png"
  darkSrc="/img/oss-admin-users-dark.png"
  alt="Settings, Members, listing each member with their username, roles, status and when they were last seen"
/>

A new member gets the default role, which is `user` unless you change **Default role** under **Settings → Authentication → New members**.

## Roles

Three roles ship with Marmot. They are built in, so they can't be edited or deleted.

| Role | Grants |
| --- | --- |
| `admin` | Every permission. |
| `user` | Read-only: assets, the glossary, ingestion runs, teams and metrics. Also lets people use [Ask Marmot](../ask-marmot.md), which has only their own permissions, ask for changes through [plugin tools](../plugin-tools.md) and approve them on pipelines they own. |
| `analyst` | Run queries on every source that [answers them](../data-queries.md), and nothing else. Give it to someone beside `user`. |

For anything else, create a role under **Settings → Roles → Create role**. You can pick permissions in the visual editor or write the role as a document of `resource:action` keys, and a built-in role can be duplicated as a starting point.

If your Marmot already had a role called `analyst`, or once had one that was deleted, an upgrade doesn't add the built-in one. Your own role stays as it is.

Someone with several roles gets every permission in them. Nothing subtracts, so the only way to take a permission back is to remove the role that carries it.

<ThemedImg
  lightSrc="/img/oss-admin-roles-light.png"
  darkSrc="/img/oss-admin-roles-dark.png"
  alt="The user role in Settings, Roles, showing the permissions it grants"
/>

## Permissions

| Permission | Allows |
| --- | --- |
| `assets:view` | See assets, their schemas, documentation and lineage. |
| `assets:manage` | Create, edit and delete assets. |
| `assets:query` | Run read-only queries against catalogued data. |
| `glossary:view` / `glossary:manage` | Read terms; create, edit and delete them. |
| `ingestion:view` | See pipelines and their run history. A pipeline's own settings, such as its host and account, stay hidden: viewers see only its tags, filters and links. |
| `ingestion:manage` | Create, edit and delete pipelines, and see how each one reaches its source. |
| `ingestion:serve` | Serve queries from plugins that run outside Marmot. See [serving queries from your network](serving-plugins.md). |
| `access:view` | See the query log in **Query audit**. |
| `access:manage` | Choose which sources answer queries. |
| `teams:view` / `teams:manage` | Read teams; create, edit and delete them. |
| `users:view` / `users:manage` | Read members; add, edit and remove them. |
| `roles:manage` | Create roles and change what they grant. |
| `service_accounts:view` / `service_accounts:manage` | Read service accounts; create them and issue their API keys. |
| `sso:manage` | Manage single sign-on group mappings. |
| `metrics:view` | See catalog metrics and usage in **Insights**. |
| `models:view` | See which [language models](models.md) are connected and which are the defaults. |
| `models:manage` | Connect, change, test and delete language models, and choose the defaults. |
| `chat:link` | Link your own Slack, Discord or Telegram account. |
| `chat:manage` | Connect chat bots, choose their channels, unlink accounts and choose whether changes are approved in chat. |
| `assistant:use` | Use [Ask Marmot](../ask-marmot.md). |
| `assistant:manage` | Change how long Ask Marmot conversations are kept. |
| `tool:use` | Read and ask for changes through [plugin tools](../plugin-tools.md). |
| `tool:approve` | [Approve changes](../approve-changes.md) to the pipelines you own. |
| `tool:manage` | [Stop every agent and change](../approve-changes.md#stop-everything), see the runner and, with `assets:view`, export the change log. With `ingestion:manage`, switch tools on for a pipeline. |
| `tasks:view` | See the [agents](../agent-access.md) Marmot runs, their instructions and their runs, without what they found. |
| `tasks:manage` | Create agents, and change, run and delete your own. |
| `tasks:read` | Read what every agent found. |
| `agents:emit` | Record agent run telemetry. For AI agents, not people. |

Searching members by name, as the owner, mention and team member pickers do, needs `users:view` or a permission to edit something people are assigned to: `assets:manage`, `glossary:manage`, `teams:manage` or `ingestion:manage`. Anonymous visitors get it only if the anonymous role holds one of these.

Two of these carry more than their name suggests. `roles:manage` can grant itself every other permission, so it's effectively administrative. `service_accounts:manage` can issue a key for any account, including one more privileged than the holder.

<TipBox variant="warning" title="Ingestion credentials">
`ingestion:manage` decides who may point Marmot at a new database. Source credentials are encrypted at rest and never returned by the API, but treat it as a platform-team permission.
</TipBox>

## Teams

Teams in open source Marmot express ownership, not access. A team owns assets and data products and receives their notifications, but it carries no roles, so adding someone to one doesn't change what they can reach. The one exception is a team that owns a pipeline: its members can [approve changes](../approve-changes.md#who-can-approve) made through it. Grant roles to people and use teams to say who's responsible.

<ThemedImg
  lightSrc="/img/oss-admin-teams-light.png"
  darkSrc="/img/oss-admin-teams-dark.png"
  alt="Settings, Teams, listing teams with their members"
/>

A team's membership can follow a group in your identity provider. Under **Settings → Authentication**, select **Add group mapping** and map a group to a team, a role or both; it applies at every sign-in, and a mapped role replaces the base role. [Single sign-on](Authentication/index.md#manage-sign-in-in-settings) covers the options, including creating a team for every group automatically.

## Service accounts

A service account is a principal with no person behind it: CI, an ingestion job or an AI agent. It holds roles as a member does and authenticates with an API key.

Under **Settings → Service accounts**, select **Create service account**, give it a role and open it to create keys:

<ThemedImg
  lightSrc="/img/oss-service-accounts-light.png"
  darkSrc="/img/oss-service-accounts-dark.png"
  alt="Settings, Service accounts, listing accounts with their roles, when each was last used and its status"
/>

An account holds up to 5 keys, each with its own name and optional expiry. A key is shown once, when it's created, because Marmot stores only a hash. **Rotate key** replaces a key's secret straight away and keeps its name and expiry; to change over without a gap, create a second key first and delete the old one once nothing uses it.

<ThemedImg
  lightSrc="/img/oss-service-account-keys-light.png"
  darkSrc="/img/oss-service-account-keys-dark.png"
  alt="A service account's page, with its roles and its API keys"
/>

From the CLI:

```bash
marmot service-accounts create --name support-triage-agent \
  --description "Answers questions in #data-help. Owned by Data Platform." \
  --roles <role-id>

marmot service-accounts apikeys create \
  --service-account <id> --name production --expires-in-days 90
```

A few habits keep this manageable:

- One account per consumer, so each can be told apart and revoked on its own.
- Put the owner in the description. A year from now, that's what unblocks a rotation.
- Give an ingestion identity a custom role with `assets:manage` and nothing else, rather than `admin`.
- Set an expiry. A key with no expiry outlives the reason it was created.

## Your own API keys and apps

Anyone can create personal API keys that act as them, and see the apps they've allowed to sign in as them, on their [account page](account.md). Use a personal key for your own scripts; anything that runs without you belongs on a service account, so it survives your leaving and can be revoked without locking you out.

## Check what someone can do

Roles apply to the whole instance, so the answer is always which roles someone holds and what those roles grant. **Settings → Members** and each service account's page show the roles, and opening a role under **Settings → Roles** shows its permissions.

When something is refused, the server answers `403` and names the permission it wanted. Match it against [Permissions](#permissions) to find the role to grant.

To see which identity a token or API key belongs to, ask the API:

```bash
curl -s https://marmot.example.com/api/v1/users/me \
  -H "X-API-Key: $MARMOT_API_KEY" | jq '.roles'
```

`marmot users me` does the same for your CLI session.

## Lock an instance down

Marmot's default is a catalog everyone signed in can read, which is usually right: a catalog's value is that people find things in it. If yours holds something narrower:

1. Leave [anonymous access](anonymous-access.md) off, so every reader signs in.
2. Give the `analyst` role, and any other role with `assets:query`, to few people, so only the people who need rows can read them.
3. Lower the default role (**Default role** under **Settings → Authentication → New members**) and give wider roles through group mappings.
4. Don't catalog what must not be read. Marmot stores metadata, not data, but a column name can still be sensitive.

If one team should see one set of assets and nothing else, that needs per-resource access, which is part of [Marmot Cloud](../Cloud/access-control.md).

## Next steps

- [Your account](account.md): your profile, personal API keys and connected apps.
- [Single sign-on](Authentication/index.md): sign people in with Google, GitHub, Okta, Auth0, Keycloak or any OIDC provider.
- [Anonymous access](anonymous-access.md): let people browse the catalog without signing in.
- [MCP server](../MCP/index.md): give an AI agent its own service account.
