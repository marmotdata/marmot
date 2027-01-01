---
title: Okta OIDC
description: Configure Okta as an authentication provider
---

# Okta OIDC

Marmot supports Okta as an OIDC provider for Single Sign-On authentication.

## Create an Okta application

1. Log in to your Okta Admin Console
2. Navigate to **Applications** → **Applications**
3. Select **Create App Integration**
4. Select **OIDC - OpenID Connect** as the sign-in method
5. Select **Web Application** as the application type
6. Configure your application:
   - **App integration name**: `Marmot`
   - **Grant type**: Check **Authorization Code**
   - **Sign-in redirect URIs**: `https://your-marmot-domain.com/auth/okta/callback`
   - **Sign-out redirect URIs**: `https://your-marmot-domain.com`
7. Select **Save**

After creating the application, note:

- **Client ID**: Found on the **General** tab
- **Client Secret**: Found on the **General** tab
- **Okta Domain**: Your Okta organisation URL (e.g., `https://dev-12345.okta.com`)

## Configure Marmot

You must set `MARMOT_SERVER_ROOT_URL` to the public URL of your Marmot instance. This is used to build OAuth callback URLs.

```bash
export MARMOT_SERVER_ROOT_URL="https://marmot.example.com"
```

Then set the following environment variables:

```bash
export MARMOT_AUTH_OKTA_ENABLED=true
export MARMOT_AUTH_OKTA_CLIENT_ID="your-client-id"
export MARMOT_AUTH_OKTA_CLIENT_SECRET="your-client-secret"
export MARMOT_AUTH_OKTA_URL="https://dev-12345.okta.com"
```

Or configure via `config.yaml`:

```yaml
auth:
  okta:
    enabled: true
    client_id: "your-client-id"
    client_secret: "your-client-secret"
    url: "https://dev-12345.okta.com"
```

Restart Marmot and the Okta sign-in button appears on the sign-in page.

## Team sync

Marmot can automatically sync users to teams based on Okta group memberships.

Enable team sync:

```yaml
auth:
  okta:
    team_sync:
      enabled: true
      strip_prefix: "marmot-"
      group:
        claim: "groups"
        filter:
          mode: "regex"
          pattern: "^marmot-.*"
```

To include groups in the ID token:

1. In your Okta application, go to **Sign On** tab
2. Select **Edit** next to **OpenID Connect ID Token**
3. Under **Groups claim type**, select **Filter**
4. Configure the filter with claim name `groups` and pattern `.*`

## Custom TLS configuration

If your Okta instance uses a self-signed certificate or a certificate signed by an internal CA (e.g. Okta on-prem or via a proxy), you can configure Marmot to trust it:

```yaml
auth:
  okta:
    enabled: true
    client_id: "your-client-id"
    client_secret: "your-client-secret"
    url: "https://okta.internal"
    tls:
      ca_cert_path: "/etc/ssl/certs/internal-ca.pem"
```

Or via environment variables:

```bash
export MARMOT_AUTH_OKTA_TLS_CA_CERT_PATH="/etc/ssl/certs/internal-ca.pem"
```

To skip TLS verification entirely (not recommended for production):

```bash
export MARMOT_AUTH_OKTA_TLS_INSECURE_SKIP_VERIFY=true
```

If your Okta instance requires mutual TLS (mTLS), you can provide a client certificate and key:

```yaml
auth:
  okta:
    tls:
      ca_cert_path: "/etc/ssl/certs/internal-ca.pem"
      cert_path: "/etc/ssl/certs/client.pem"
      key_path: "/etc/ssl/private/client-key.pem"
```

| Field                      | Description                                          |
| -------------------------- | ---------------------------------------------------- |
| `tls.ca_cert_path`         | Path to a PEM-encoded CA certificate to trust        |
| `tls.cert_path`            | Path to a PEM-encoded client certificate for mTLS    |
| `tls.key_path`             | Path to the client certificate's private key         |
| `tls.min_version`          | Minimum TLS version: `1.2` or `1.3` (default: `1.2`) |
| `tls.insecure_skip_verify` | Skip TLS certificate verification (default: `false`) |
