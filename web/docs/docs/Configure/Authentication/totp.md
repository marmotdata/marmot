---
title: Two-factor authentication
description: Ask local username and password accounts for a code from an authenticator app, optionally or for everyone.
---

# Two-factor authentication

Two-factor authentication asks members who sign in with a password for a code from an authenticator app (TOTP), or a one-use recovery code. It is off by default.

It covers password sign-in only. Single sign-on follows your identity provider's own policy, and API keys, service accounts and MCP clients authenticate as before.

## Before you start

Set a server encryption key, which Marmot uses to store authenticator secrets:

```bash
marmot generate-encryption-key
```

Pass it as `MARMOT_SERVER_ENCRYPTION_KEY` and keep it. Without it, members cannot enrol, even when `server.allow_unencrypted` is on. If it is lost, an administrator has to reset every second factor.

## Turn it on

```yaml
auth:
  totp:
    enabled: true
    required: false
    issuer: Marmot
```

Or with environment variables:

```bash
MARMOT_AUTH_TOTP_ENABLED=true
MARMOT_AUTH_TOTP_REQUIRED=false
MARMOT_AUTH_TOTP_ISSUER=Marmot
```

| Key | Description | Default |
| --- | --- | --- |
| `auth.totp.enabled` | Let local accounts enrol, and ask enrolled ones for a code | `false` |
| `auth.totp.required` | Make every local account enrol at its next password sign-in. Needs `enabled` and an encryption key | `false` |
| `auth.totp.issuer` | The name authenticator apps show | `Marmot` |

Turning `enabled` off stops asking enrolled members for a code too.

With `required` on, members who have not enrolled lose their current password sessions and set up an authenticator before they can continue. Nobody can turn their own second factor off.

## Enrol

1. Open **Account** and select **Set up authenticator**.
2. Enter your password and scan the QR code, or type the setup key. Setup expires after ten minutes.
3. Enter a code from the app.
4. Save the ten recovery codes. They are shown once, and each works once.

Replacing the recovery codes or turning the second factor off asks for your password and a code. Enrolling, turning it off or having it reset signs out your other sessions. Confirming your identity with a password also asks for a code from the app or a recovery code.

## Help a member who is locked out

In **Settings → Members**, open the member's menu. Both actions need `users:manage`, and you cannot use them on your own account:

- **Reset two-factor authentication** removes their authenticator and recovery codes. It needs a signed-in session rather than an API key.
- **Require password change** signs them out and asks for a new password at their next sign-in, without you choosing one.

Five wrong codes in five minutes lock the second factor for five minutes, then longer each time, up to 24 hours. A reset clears the lock.

## Sign in through the API

`POST /api/v1/users/login` answers with a session, or with an `mfa_token` and the step that comes next:

| Response field | Next request |
| --- | --- |
| `requires_password_change` | `POST /api/v1/users/login/password` with `mfa_token` and `new_password` |
| `requires_totp` | `POST /api/v1/users/login/totp` with `mfa_token` and `code` |
| `requires_totp_enrollment` | `POST /api/v1/users/login/totp/setup`, then `/confirm`, with `mfa_token` and, to confirm, `code` |

When confirming your identity with `POST /api/v1/auth/step-up/password`, an account with two-factor authentication enabled answers with `requires_totp` and an `mfa_token`; finish with `POST /api/v1/auth/step-up/totp` using `mfa_token` and `code`.

Each step can answer with another one. An `mfa_token` is not a session: it works once, for one step, and expires after five minutes (ten for enrolment).

## Next steps

- [Single sign-on](./index.md): sign people in through your identity provider.
- [Users, roles and access](../access-control.md): what each role grants.
