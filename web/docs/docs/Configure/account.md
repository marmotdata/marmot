---
title: Your account
description: Change your job title, theme, language and password, see your roles, and manage your personal API keys and the apps that sign in as you.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Your account

**Account** holds your profile, your preferences and the credentials that act as you. Open it from your avatar in the top bar. Everyone has an account page, whatever their role.

## Profile and appearance

The **Profile** tab shows who you are in Marmot and what you can do:

<ThemedImg
  lightSrc="/img/account-profile-light.png"
  darkSrc="/img/account-profile-dark.png"
  alt="Account, Profile tab, with the name, username and job title fields, the theme and language under Appearance, the Password section and the admin role under Roles and permissions"
  size="panel"
/>

You can change:

- **Job title**, shown to people who look you up. Select **Save profile** to keep it.
- **Theme**: **System** follows your device, or choose **Light** or **Peat**, the dark theme. It's saved to your account, so it follows you to other devices.
- **Language**: the language Marmot's interface uses for you. It changes straight away. Visitors with no preference get the server's `ui.default_language`; see the [configuration reference](index.md#interface-language).

Your name and username are set by an admin, or by your identity provider when you sign in with [single sign-on](Authentication/index.md), in which case the page says which provider.

**Roles and permissions** lists your roles, the identity provider group a role came from, your teams and every permission you hold. When something is refused, compare the permission it names with this list; [users, roles and access](access-control.md) says which role grants it.

## Change your password

**Password** appears for accounts that sign in with a username and password, not for single sign-on accounts.

1. Under **Password**, select **Change password**.
2. Enter your new password and select **Save**.

## Create a personal API key

A personal key acts as you, with your roles, and is audited under your name. Use one for your own scripts. For the terminal, `marmot login` is better: it signs in through your browser and keeps a 24-hour token per [context](../cli.md#contexts). Anything that runs without you belongs on a [service account](access-control.md#service-accounts), so it keeps working when you leave.

1. On the **API keys** tab, select **Create API key**.
2. Enter a **Name** that says where the key is used, such as `laptop-scripts`.
3. Choose an **Expiration**. **No expiration** is offered, but a key with an end date can't outlive the reason you made it.
4. Select **Create API key**.
5. Copy the key. Marmot shows it once, with an MCP configuration that uses it, then only its name.

The key named for a laptop's scripts:

<ThemedImg
  lightSrc="/img/create-personal-key-light.png"
  darkSrc="/img/create-personal-key-dark.png"
  alt="The Create API key dialog with the name laptop-scripts and an expiration of 90 days"
  size="dialog"
/>

Send the key in the `X-API-Key` header:

```bash
curl -s https://marmot.example.com/api/v1/users/me \
  -H "X-API-Key: $MARMOT_API_KEY"
```

Marmot tells you 7 days before a key expires. **Rotate key** in a key's menu replaces its secret and keeps its name and expiry; anything still using the old secret stops working until you give it the new one. **Revoke key** stops it straight away. Your keys also stop working if your account is deactivated.

## Connected apps

**Connected apps** lists the MCP clients, the CLI and other apps you've allowed to sign in as you, what each can do and until when. **Revoke** signs an app out straight away; it has to ask again before it can use Marmot as you.

## Chat accounts

**Chat accounts** links your Slack, Discord or Telegram account, so you can ask Marmot from there with your own access. See [link your account](../Chat/index.md#link-your-account).

## Notifications and subscriptions

**Notifications** turns each kind of notification on or off, and **Subscriptions** lists the assets you follow. See [notifications](../Notifications/index.md).

## Next steps

- [Users, roles and access](access-control.md): roles, permissions and service accounts.
- [MCP server](../MCP/index.md): connect an agent to Marmot as you.
- [CLI](../cli.md): sign in from the terminal with `marmot login`.
