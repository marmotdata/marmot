---
title: Workload identity
description: Marmot is an OIDC issuer for its own pipelines. Clouds, Grafana, Kubernetes and Vault trust the short-lived tokens it signs, so a source needs no stored password or key.
---

# Workload identity

Marmot signs short-lived tokens for its pipelines, secret stores and service accounts, so a source can sign in without a password or key that someone has to create, store and rotate. The system you sign in to fetches Marmot's public keys from Marmot, and Marmot connects out to that system with a token it checks against them. It works the same on Marmot Cloud and on a server you run, as long as the system can reach Marmot's keys.

[Workload identity reference](workload-identity-reference.md) lists every claim, subject, endpoint and setting.

## How it works

Each call a pipeline makes carries a token minted for that call:

<figure className="doc-diagram" role="img" aria-label="Before each call, Marmot mints a token naming the pipeline and the system it is for. The pipeline's plugin presents the token to the system, or swaps it at the system's token service for credentials of its own. The system checks the token's signature against the keys Marmot publishes, fetched from Marmot.">
  <svg viewBox="0 0 640 150" xmlns="http://www.w3.org/2000/svg">
    <rect className="doc-diagram__box doc-diagram__box--root" x="8" y="40" width="180" height="56" rx="6" />
    <text className="doc-diagram__label" x="98" y="64" textAnchor="middle">Marmot</text>
    <text className="doc-diagram__label doc-diagram__label--child" x="98" y="84" textAnchor="middle">mints a token per call</text>
    <path className="doc-diagram__line" d="M188 60 H444" />
    <path className="doc-diagram__line" d="M436 54 L444 60 L436 66" />
    <text className="doc-diagram__label doc-diagram__label--child" x="316" y="50" textAnchor="middle">presents the token</text>
    <path className="doc-diagram__line" d="M452 80 H196" />
    <path className="doc-diagram__line" d="M204 74 L196 80 L204 86" />
    <text className="doc-diagram__label doc-diagram__label--child" x="324" y="100" textAnchor="middle">fetches the public keys</text>
    <rect className="doc-diagram__box" x="452" y="40" width="180" height="56" rx="6" />
    <text className="doc-diagram__label" x="542" y="64" textAnchor="middle">Your system</text>
    <text className="doc-diagram__label doc-diagram__label--child" x="542" y="84" textAnchor="middle">checks and grants</text>
  </svg>
</figure>

1. You set the system up once to trust Marmot's issuer, and grant the pipeline what it needs there.
2. Before each run, connection test, query or tool call, Marmot mints a token that names the pipeline and the system it is for. It lasts 5 minutes, and Marmot replaces it every 2 minutes while the call lasts.
3. The plugin presents the token, or swaps it for the system's own short-lived credentials.
4. The system checks the token against Marmot's published keys and acts as the pipeline.

## What a token says

A token answers three questions, and the system you set up checks all three:

- **Who signed it.** The issuer is Marmot's address, such as `https://<instance>.marmotdata.cloud` or `https://marmot.example.com`. Systems trust that address, so it doesn't change once you rely on it.
- **Who it is for.** The subject names one pipeline, so you grant access to that pipeline, not to Marmot as a whole.
- **Where it may be used.** The audience names the one system the token is for. A token for one system is refused by every other.

Marmot decides the audience, never the pipeline's settings. For a cloud it's the audience the cloud's token service expects. For a system the token is sent to directly, such as Grafana or a Kubernetes API server, it's that system's own address, so a pipeline pointed at someone else's server never gets a token your server would accept.

## Ways a source uses it

A plugin declares how its system takes the token, and the add source form offers **Marmot's identity** wherever the plugin declares it, for a database or a cloud service under **Other ways to sign in**:

- **Your cloud swaps it for credentials.** Google Cloud, AWS and Azure exchange the token at their token service for a short-lived credential bound to the pipeline.
- **Your cloud makes a database password with it.** On Amazon RDS, Cloud SQL and Azure, the cloud's credentials make a short-lived password for PostgreSQL, MySQL, MariaDB or SQL Server, sent over TLS.
- **The system accepts it directly.** Grafana and Kubernetes check the token on each request and sign the pipeline in as a user of its own.
- **The system swaps it for its own token.** Databricks exchanges the token at the workspace for a Databricks token of a service principal, once per run.
- **A secret store reads a password with it.** For a system that can't take a token, a [secret store](Cloud/secret-stores.md) signs in to your vault with its own token and reads the password before each run.

Choosing **Marmot's identity** shows the values the system needs (issuer, key set URL, subject and audience) and the plugin's own setup steps with them filled in, before you save the pipeline.

## Names or ids

A pipeline's subject is `pipeline:<pipeline-name>` by default. Names read well in a grant, but a renamed pipeline loses what was granted to its old name, and a new pipeline given a deleted pipeline's name gains it.

A server can name pipelines by id instead, as `pipeline-id:<pipeline-id>`. An id never changes and is never reused, so use ids when grants should outlive renames or when many people create pipelines. Switching changes every pipeline's subject, so choose before you set up trust. On a server you run, set `workload_identity.pipeline_subject`; [Set up workload identity](Configure/workload-identity.md) shows how.

## Keys

Marmot generates its signing keys, keeps them encrypted with the server's encryption key and publishes only the public halves. A key is replaced with an overlap: the next key is published a day before it signs, and the old one stays published until the last token it signed has expired, so systems that cache keys never see a token they can't check. A key that may have leaked can be replaced at once instead, which stops its tokens working straight away. Every token Marmot mints is recorded, with its subject, audience and id, never the token itself.

## Runners

A [runner](Configure/serving-plugins.md) signs in with credentials you give it in your network, such as its own Kubernetes service account or a cloud instance role, not with Marmot's identity. That keeps the point of a runner: a Marmot that someone took over still can't reach what only the runner can. A plugin's token file setting, where it has one, lets a runner present its own token.

## Limitations

- The system must reach Marmot's keys. AWS, Azure and most SaaS systems fetch them from the internet, so Marmot's address must be public for them. Grafana, Kubernetes and Vault need network reach only, and Google Cloud and Grafana can take the keys as a file instead.
- A system that can't trust an external issuer, such as GitHub or a self-managed PostgreSQL, still needs a connection or a password from a secret store.
- Cloud SQL signs in service accounts, not pipelines, so each pipeline impersonates a service account of its own.
- Azure allows 20 federated credentials per identity, each matching one subject exactly, so plan 1 app registration or managed identity per 20 pipelines.
- Kubernetes takes one authentication config per cluster, and GKE takes no external issuer at all. Use the GKE plugin there.

## Next steps

- [Set up workload identity](Configure/workload-identity.md): turn it on for a server you run.
- [Workload identity reference](workload-identity-reference.md): claims, subjects, endpoints and settings.
- [Connect Grafana](Cloud/Guides/grafana.md): a pipeline that signs in to Grafana with no service account token.
- [Connect Databricks](Cloud/Guides/databricks.md): a pipeline that signs in to Databricks with no personal access token.
