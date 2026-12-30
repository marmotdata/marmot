---
title: Single sign-on
description: Sign people in to open source Marmot with Google, GitHub, GitLab, Okta, Auth0, Keycloak, Slack or any OIDC provider, and manage sign-in under Settings.
---

# Single sign-on

Marmot signs people in through your identity provider over OAuth or OIDC. You can turn on several providers at once, and people pick one on the sign-in page. Accounts are matched by email address, so the same person signing in through two providers is one member.

Providers are defined in your server configuration. Group mappings, the role new members get and whether password sign-in stays on are managed under **Settings → Authentication**.

This page is about people signing in to Marmot. AI assistants and MCP clients sign in through Marmot's own OAuth server instead; see [Registration and consent](../../MCP/connect-a-client.md#registration-and-consent).

import { DocCard, DocCardGrid } from '@site/src/components/DocCard';

## Before you start

`server.root_url` is set to the address people use to reach Marmot, because every provider's callback URL is built from it:

```yaml
server:
  root_url: https://marmot.example.com
```

`MARMOT_SERVER_ROOT_URL` does the same.

## Set up a provider

Register an application with your provider, add its client ID and secret to your configuration and restart Marmot. The guide for your provider has the details:

<DocCardGrid>
  <DocCard title="Generic OIDC" description="Any OIDC provider, with team sync" docId="Configure/Authentication/generic-oidc" icon="mdi:shield-key-outline" />
  <DocCard title="Google" description="Google Workspace accounts" docId="Configure/Authentication/google-oidc" icon="mdi:google" />
  <DocCard title="GitHub" description="GitHub accounts over OAuth" docId="Configure/Authentication/github-oauth" icon="mdi:github" />
  <DocCard title="GitLab" description="GitLab.com or self-managed GitLab" docId="Configure/Authentication/gitlab-oidc" icon="mdi:gitlab" />
  <DocCard title="Keycloak" description="Keycloak realms, with team sync" docId="Configure/Authentication/keycloak-oidc" icon="simple-icons:keycloak" />
  <DocCard title="Okta" description="Okta, with team sync" docId="Configure/Authentication/okta-oidc" icon="simple-icons:okta" />
  <DocCard title="Slack" description="Slack workspace accounts" docId="Configure/Authentication/slack-oidc" icon="mdi:slack" />
  <DocCard title="Auth0" description="Auth0 tenants, with team sync" docId="Configure/Authentication/auth0-oidc" icon="simple-icons:auth0" />
</DocCardGrid>

## Manage sign-in in Settings

**Settings → Authentication** has three parts, and needs `sso:manage`:

- **Single sign-on providers** lists the providers in your configuration. **Turn off** hides one from the sign-in page without editing the configuration.
- **Group mappings** maps a group from your identity provider to a role, a team or both. Mappings apply at every sign-in, and a mapped role replaces the base role. Select **Add group mapping** and enter the group name exactly as the provider sends it.
- **New members** decides what happens on someone's first sign-in: whether **Create members on their first single sign-on** is on (when it's off, only invited people can sign in), the **Default role** they get, which is the base role, a **Default team** and whether **Allow password sign-in** stays on. Admins can always sign in with a password, in case the provider is down.

If a role is deleted while it's still the default role or part of a group mapping, people can still sign in, but Marmot leaves that role out. Someone who gets no other role has none until an admin gives them one under **Settings → Members**, and the server log names the missing role.

To create a team for every group automatically instead of mapping them one by one, turn on `team_sync` in the provider's configuration. The Okta, Auth0, Keycloak and generic OIDC guides show how.

Every sign-in at your provider, including the fresh sign-in Marmot asks for before a sensitive action, is sent with a PKCE challenge (`S256`). At an OIDC provider it also carries a nonce, and an ID token without that nonce is refused. If your provider is set up to require PKCE for Marmot's client, that works without further changes.

Single sign-on takes up an invitation for the same email address only while the invitation is still valid and only when the provider says it verified the address (`email_verified` is `true`). A provider that leaves the claim out, such as some Microsoft Entra set-ups, can't claim an invitation, so send that person the invitation link instead. New accounts from single sign-on are named by the lower-cased email address the provider gives, and a sign-in that gives no valid address is refused.

## Tokens from your identity provider

Besides the sign-in page, Marmot accepts a token your identity provider issued in two places: as a `Bearer` token on API and MCP requests, and as the `subject_token` of a token exchange at `POST /oauth/token`. The CLI, the web app, MCP clients and the SDKs' workload identity don't need this, because they sign in through Marmot itself or send an ID token. It's for your own tools that already hold a token from the provider.

An identity provider issues tokens to every application registered with it, so Marmot checks that a token was issued for Marmot before it trusts it:

- **ID tokens and JWT access tokens** must be signed with a key the provider publishes, come from the provider's issuer, be unexpired and name in `aud` either the provider's `client_id` or one of its `allowed_audiences`.
- **Opaque access tokens**, those without the three dot-separated parts of a JWT, are refused unless the provider has `accept_opaque_access_tokens: true`, and even then only through the token exchange, never as a `Bearer` token. Marmot can only pass such a token to the provider's userinfo endpoint, which says whose token it is but not which application it was issued to.

```yaml
auth:
  okta:
    enabled: true
    client_id: "your-client-id"
    client_secret: "your-client-secret"
    url: "https://your-org.okta.com/oauth2/your-auth-server-id"
    allowed_audiences:
      - "api://marmot"
```

Here `api://marmot` is the audience of an Okta authorization server set up for Marmot alone.

| Setting | What it does |
|---------|--------------|
| `allowed_audiences` | Audiences accepted in a token besides `client_id`, such as the identifier of an API your provider issues access tokens for. Applies to ID tokens and JWT access tokens. Environment variable `MARMOT_AUTH_<PROVIDER>_ALLOWED_AUDIENCES`, comma-separated. |
| `accept_opaque_access_tokens` | Accept access tokens that aren't JWTs, checked only by the provider's userinfo endpoint (default `false`). Environment variable `MARMOT_AUTH_<PROVIDER>_ACCEPT_OPAQUE_ACCESS_TOKENS`. |

Only list an audience in `allowed_audiences` that no other application receives. Tokens for a shared audience, such as Keycloak's `account` or the `api://default` audience of Okta's default authorization server, are issued to many applications, and listing one lets every one of them sign in to Marmot. Set up an audience in your identity provider that only Marmot uses and list that instead.

A token from your identity provider issued before someone was signed out of all sessions no longer works, either as a bearer token or through the exchange. An opaque token, or a JWT without an issue time (`iat`), says nothing about when it was issued, so it is treated as issued before the sign-out and refused for 24 hours after it. That includes new tokens of that kind, so a tool using opaque tokens stops working for that person for 24 hours. Marmot compares `iat` with the time of the sign-out without leeway, so keep your identity provider's clock in sync. A provider token sent as a bearer token can't create API keys or other credentials either.

The Marmot token the exchange returns acts for you the way a connected app does. It doesn't count as a recent sign-in, so changing your password with it needs your current password. It also can't allow apps on the consent screen, create or rotate API keys or service account keys, create users or invites, set a password or link a sign-in to an account. Do those in Marmot itself.

Turning on `accept_opaque_access_tokens` means any application registered with your identity provider can sign its users in to Marmot with the tokens it holds, and with **Create members on their first single sign-on** on, create members. Turn it on only when every application your provider issues tokens to is one you trust with access to Marmot.

What each provider issues:

| Provider | Access tokens | To exchange them |
|----------|---------------|------------------|
| Google, Slack, GitLab | Opaque | `accept_opaque_access_tokens: true`, or exchange an ID token instead |
| Keycloak | JWT, usually with `aud` set to `account`, which every client in the realm can receive | Add an **Audience** mapper to the Marmot client, or to a client scope only Marmot's clients request, that includes Marmot's client ID. Don't list `account` |
| Okta | JWT from a custom authorization server, with that server's audience | Create an authorization server, or an access policy limited to Marmot's clients, with an audience only Marmot uses, and list it in `allowed_audiences`. Don't list `api://default` while other applications use the default server |
| Auth0 | JWT when an API `audience` is requested, otherwise opaque | Create an API for Marmot and list its identifier in `allowed_audiences` |
| Generic OIDC | Depends on the provider | Check a token's `aud` claim. Marmot's client ID needs nothing more; an audience only Marmot uses goes in `allowed_audiences`; otherwise set one up in your provider first |

Microsoft Entra ID through Generic OIDC: only access tokens requested for Marmot's own app registration can be checked. Expose an API on that registration, set `accessTokenAcceptedVersion` to `2` in its manifest so tokens come from the v2.0 issuer Marmot is configured with, request a scope of that API and list its application ID URI in `allowed_audiences` if tokens carry it rather than the client ID. Tokens for Microsoft Graph can't be checked and are refused.

GitHub is not an OIDC provider, so Marmot never accepts its tokens this way.

### Change in behaviour

Earlier versions accepted any access token the provider's userinfo endpoint accepted, whichever application it was issued to. Access tokens are now checked as [Tokens from your identity provider](#tokens-from-your-identity-provider) describes, so a tool that exchanges access tokens may need `allowed_audiences` or `accept_opaque_access_tokens` added to its provider. `allowed_audiences` used to replace `client_id` for ID tokens and now adds to it.

## Next steps

- [Two-factor authentication](./totp.md): protect password sign-in with an authenticator app.
- [Users, roles and access](../access-control.md): what each role grants.
- [Anonymous access](../anonymous-access.md): let people browse without signing in.
