---
title: Set up workload identity
description: Turn your Marmot server into an OIDC issuer so pipelines sign in to clouds, Grafana and Kubernetes without stored passwords or keys, and rotate its signing keys.
---

import { Steps, Step, TipBox } from '@site/src/components/Steps';

# Set up workload identity

Make your Marmot server an OIDC issuer, so pipelines sign in with [workload identity](../workload-identity.md) instead of a stored password or key. The systems that trust Marmot fetch its public keys from your server, so your server must be reachable from them.

## Before you start

- Marmot is served over https at a stable address, the one systems will trust. A path after the host isn't supported.
- You can set `server.encryption_key`, which Marmot encrypts its signing keys with. Pass it in the `MARMOT_SERVER_ENCRYPTION_KEY` environment variable rather than the config file, because Marmot doesn't expand variables such as `${...}` in the file.
- Every system you want to trust Marmot can reach that address. AWS and Azure fetch keys from the internet; Grafana, Kubernetes and Vault need network reach only.

<Steps>
<Step title="Set the issuer">

The issuer is `server.root_url` unless you set `workload_identity.issuer`. Set it only when the address systems use differs from the root URL:

```yaml
server:
  root_url: https://marmot.example.com
workload_identity:
  issuer: https://marmot.example.com
```

Plain http is accepted for `localhost` only. A root URL that can't be an issuer leaves workload identity off with a warning; an explicit `workload_identity.issuer` that can't be one stops the server.

</Step>
<Step title="Optional: name pipelines by id">

Pipelines are named `pipeline:<pipeline-name>` in tokens. To use ids, which survive renames and are never reused, set:

```yaml
workload_identity:
  pipeline_subject: id
```

Choose before you set up trust anywhere: switching changes every pipeline's subject.

</Step>
<Step title="Restart Marmot">

Marmot creates its signing keys on first start and logs `Workload identity issuer ready` with the issuer. Every replica shares the same keys.

</Step>
</Steps>

## Check that it worked

Fetch the discovery document from where a trusting system would:

```bash
curl https://marmot.example.com/.well-known/openid-configuration
```

The `issuer` in the response must match the address exactly. In the add source form, plugins that support it now offer **Marmot's identity** first.

## Rotate the signing key

Rotate the key on a schedule, or at once if it may have leaked. A graceful rotation publishes the next key now and signs with it after an overlap, 24 hours by default, so systems that cache keys fetch it first:

```bash
curl -X POST https://marmot.example.com/api/v1/workload-identity/keys/rotate \
  -H "Authorization: Bearer ${MARMOT_API_KEY}"
```

For a key that may have leaked, rotate immediately. Tokens the old key signed stop working at once, and other replicas pick the new key up within a minute:

```bash
curl -X POST https://marmot.example.com/api/v1/workload-identity/keys/rotate \
  -H "Authorization: Bearer ${MARMOT_API_KEY}" \
  -d '{"immediate": true}'
```

Rotating needs `users:manage`. Some systems take the keys as a file, such as Grafana with `jwk_set_file` or a Google Cloud provider with an uploaded key set. Give them the new file before the overlap ends.

<TipBox variant="warning" title="The issuer is permanent">
Every system that trusts Marmot names its issuer. If your server's address changes, set `workload_identity.issuer` to the old address while you move each trust to the new one, or tokens stop working everywhere at once.
</TipBox>

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `The workload identity issuer needs server.encryption_key to keep its signing keys encrypted` | Set `server.encryption_key`. For a laptop only, `workload_identity.allow_unencrypted_key: true` stores them unencrypted |
| `The workload identity issuer must be this server's https origin` | Serve Marmot over https and set `server.root_url` to that address, with no path |
| `this source signs in with Marmot's identity, but this server has no workload identity issuer` | The server started without an issuer. Check its log for why |
| AWS or Azure refuses the token with an issuer or key error | The system can't fetch your keys. Make the issuer reachable from the internet |
| `The workload identity issuer has changed` in the log | Systems still trust the old issuer. Update them, or set `workload_identity.issuer` back |

## Next steps

- [Workload identity reference](../workload-identity-reference.md): claims, subjects and settings.
- [Connect Grafana](../Cloud/Guides/grafana.md): a first source that signs in with Marmot's identity.
