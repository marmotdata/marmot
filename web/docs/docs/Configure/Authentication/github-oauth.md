---
title: GitHub OAuth
description: Configure GitHub as an authentication provider
---

# GitHub OAuth

Marmot supports GitHub as an OAuth provider for Single Sign-On authentication.

## Create a GitHub OAuth app

1. Log in to GitHub
2. Navigate to **Settings** → **Developer settings** → **OAuth Apps**
   - Personal accounts: [https://github.com/settings/developers](https://github.com/settings/developers)
   - Organisations: `https://github.com/organisations/YOUR-ORG/settings/applications`
3. Select **New OAuth App**
4. Fill in the application details:
   - **Application name**: `Marmot`
   - **Homepage URL**: `https://your-marmot-domain.com`
   - **Authorisation callback URL**: `https://your-marmot-domain.com/auth/github/callback`
5. Select **Register application**

## Generate a client secret

1. On the application page, select **Generate a new client secret**
2. Copy the client secret immediately

Note the **Client ID** and **Client Secret** from the application page.

## Configure Marmot

You must set `MARMOT_SERVER_ROOT_URL` to the public URL of your Marmot instance. This is used to build OAuth callback URLs.

```bash
export MARMOT_SERVER_ROOT_URL="https://marmot.example.com"
```

Then set the following environment variables:

```bash
export MARMOT_AUTH_GITHUB_ENABLED=true
export MARMOT_AUTH_GITHUB_CLIENT_ID="your-client-id"
export MARMOT_AUTH_GITHUB_CLIENT_SECRET="your-client-secret"
```

Or configure via `config.yaml`:

```yaml
auth:
  github:
    enabled: true
    client_id: "your-client-id"
    client_secret: "your-client-secret"
```

Restart Marmot and the GitHub sign-in button appears on the sign-in page.
