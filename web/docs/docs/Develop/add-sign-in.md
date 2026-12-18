---
title: Add a sign-in to your plugin
description: Let a community plugin sign in with OAuth, GitHub, Marmot's identity or an AWS role, so the plugin holds only a short-lived token and never the secret behind it.
---

import { Steps, Step } from '@site/src/components/Steps';

# Add a sign-in to your plugin

Let the people who run your community plugin sign in from the pipeline form instead of pasting a long-lived key. Marmot runs the sign-in and hands the plugin only a short-lived token, for hosts its [network rules](plugin-manifest-reference.md#network) already reach. Marmot connects out to the provider's token endpoint. The provider sends the person's browser back to Marmot and never connects to Marmot itself. A plugin that takes an API key or a password in its settings keeps working unchanged.

| Sign-in | The person | The plugin gets |
| --- | --- | --- |
| [OAuth](#oauth) | Selects **Sign in with** the provider in the pipeline form | A fresh access token in one setting before each call |
| [GitHub](#github) | Connects the pipeline to GitHub | A GitHub token for the repositories chosen |
| [Marmot's identity](#marmots-identity) | Sets up the system to trust Marmot once | A token Marmot mints for the pipeline, for one audience |
| [AWS roles](#aws-roles) | Names a role that trusts Marmot, or a profile | Credentials for the role, from the Security Token Service |

## Before you start

- Your plugin has a `marmot-plugin.yaml` and runs with `marmot plugins dev`, as in [Create a community plugin](create-community-plugin.md).
- It makes every connection with `pluginsdk.HTTPClient(ctx)` or `pluginsdk.Dialer(ctx)`.

## OAuth

Use an OAuth sign-in for a service with OAuth apps, such as a SaaS API. Marmot runs the authorisation code flow with PKCE against its own redirect URI and keeps the client secret and the refresh token encrypted. Before each call it writes a fresh access token into one setting.

<Steps>
  <Step title="Declare the sign-in">

Name the provider's sign-in host under `network` and add the sign-in. Both URLs must be `https` at a host a `host` rule names:

```yaml
permissions:
  network:
    - host: api.kelp-data.com
      port: 443
    - host: auth.kelp-data.com
      port: 443
  sign_in:
    - type: oauth2
      authorize_url: https://auth.kelp-data.com/oauth/authorize
      token_url: https://auth.kelp-data.com/oauth/token
      scopes: [catalog.read]
      token_field: access_token
```

  </Step>
  <Step title="Take the token from the setting">

Add the setting `token_field` names, marked sensitive, and send it on each request:

```go
type Config struct {
    pluginsdk.BaseConfig `json:",inline"`

    AccessToken string `json:"access_token" label:"Access token" sensitive:"true"`
}
```

The pipeline form shows **Sign in with** the provider in place of the field, and still takes a pasted token.

  </Step>
  <Step title="Tell administrators to register an OAuth app">

Your README says where to create the OAuth app at the provider and which scopes to grant. The administrator registers its client ID and secret in Marmot under **Settings**, **Integrations**, **Community plugin sign-ins**, using the **Redirect URI** shown there. See [Install community plugins](../Configure/install-community-plugins.md#set-up-a-plugins-sign-in).

  </Step>
</Steps>

## GitHub

Use the GitHub sign-in for a plugin that reads GitHub. It reuses Marmot's [GitHub connection](../Configure/github-app.md), and the token covers only the repositories and the read or write access chosen when the pipeline was connected.

Declare the sign-in and a rule for the GitHub API:

```yaml
permissions:
  network:
    - host: api.github.com
      port: 443
  sign_in:
    - type: github
```

Give the config the two settings the built-in GitHub plugin has: a hidden, sensitive `connection` setting, which holds the pipeline's GitHub connection, and a sensitive `token` setting. Before each call Marmot swaps the connection for a short-lived token in `token`. A token set in `token` is used as it is. The pipeline form shows **Connect to GitHub** in place of the `token` setting, and still takes a pasted token. If the config has an `owner` setting, connecting fills it with the account the GitHub App was installed on.

## Marmot's identity

Use Marmot's identity for a system that can trust an external OpenID Connect issuer, such as a Kubernetes API server, Grafana or Azure. The system trusts Marmot once, and no secret is stored anywhere. Marmot mints a token naming the pipeline as its subject, only for the audience it derives from the pipeline's settings, and only when the network rules reach that audience. See [workload identity](../workload-identity.md) for how Marmot's issuer works.

<Steps>
  <Step title="Declare the capability and the audience's host">

Add `workload_identity` and a rule that reaches the server the token goes to:

```yaml
permissions:
  network:
    - from_config: url
      default_port: 443
  capabilities: [workload_identity]
```

  </Step>
  <Step title="Declare how the system takes the token">

List the sign-in in `Meta.SignIn` and embed `pluginsdk.Federation` in the config. For a system that takes the token on each request, such as Grafana or a Kubernetes API server:

```go
Meta: pluginsdk.Meta{
    ConfigSpec: pluginsdk.GenerateConfigSpec(Config{}),
    SignIn: []pluginsdk.SignInMethod{{
        ID:       "marmot",
        Identity: pluginsdk.SignInIdentityMarmot,
        Fields:   []string{"url"},
        Federation: &pluginsdk.FederatedSignIn{
            Kind:         pluginsdk.FederationBearer,
            AudienceFrom: "url",
        },
    }},
},
```

Add `Trust` steps that tell the person how to make the system trust Marmot. The pipeline form shows them with the issuer, subject and audience filled in.

  </Step>
  <Step title="Send the token">

Wrap the brokered transport so every request carries the token, sent only to the audience's origin:

```go
transport, err := pluginsdk.IdentityBearerTransport(
    ctx, pluginsdk.Audience(raw), pluginsdk.HTTPTransport(ctx))
if err != nil {
    return nil, err
}
client := &http.Client{Transport: transport}
```

  </Step>
</Steps>

Each kind of system takes the token another way:

| System | `Kind` | Send it with |
| --- | --- | --- |
| Grafana, a Kubernetes API server | `bearer` | `IdentityBearerTransport`, or `IdentityHeaderTransport` for a header of its own |
| An OAuth server that takes a client assertion | `client-assertion` | `IdentityClientAssertion` |
| An OAuth server that exchanges tokens | `token-exchange` | `IdentityTokenExchange` |
| Azure | `cloud-sts` with `Cloud: azure` | `AzureIdentitySignIn()` and the SDK's Azure credentials. Add a rule for `login.microsoftonline.com:443` |

Test it with `plugintest.NewIssuer(t)`, a fake issuer whose tokens a fake system can verify; see the [plugin SDK reference](plugin-sdk-reference.md#sign-in-with-marmots-identity).

## AWS roles

Use the AWS sign-in for a plugin that reads AWS. Declare it, and the AWS credential helper reaches the Security Token Service in every region without a network rule for each. Add rules for the AWS services the plugin reads:

```yaml
permissions:
  network:
    - host: "*.amazonaws.com"
      port: 443
  sign_in:
    - type: aws
```

Embed `pluginsdk.AWSConfig`, or keep `pluginsdk.AWSCredentials` in a `credentials` setting, and list `pluginsdk.AWSIdentitySignIn()` in `Meta.SignIn`. A pipeline then sets `role_arn` and `region`, and `NewAWSConfig` assumes the role with Marmot's identity. Access keys in the settings also work, each with or without `then_assume` for a second role.

To offer AWS profiles, take the path of the AWS config or credentials file in a setting of your own, declare it under `files`, and copy it into `SharedConfigFiles` or `SharedCredentialsFiles` before calling `NewAWSConfig`:

```yaml
permissions:
  files:
    - from_config: aws_config_file
```

The default credential chain, a profile from the home directory and the instance metadata service are refused in the sandbox.

## Check that it worked

Run the plugin with a pipeline file that signs in, and look for its assets:

```bash
marmot plugins dev -c pipeline.yaml --dry-run
```

The review an administrator sees when installing the plugin lists each sign-in. For example, it says "Signs in through auth.kelp-data.com when you connect a pipeline".

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `token_url is at auth.kelp-data.com:443, which no network rule names; add "- {host: auth.kelp-data.com, port: 443}" to permissions.network` | Add that rule. Both OAuth URLs need a `host` rule; a `from_config` rule doesn't count |
| `sign-in is not set up: an administrator registers an OAuth app for kelp-data/warehouse's access_token sign-in first` | Register the OAuth app under **Settings**, **Integrations** |
| `one-click sign-in needs an encryption key on this Marmot` | Set `server.encryption_key` on the Marmot server |
| `plugin kelp-data/warehouse declares the github sign-in but none of its approved network rules reaches api.github.com:443, so it is not given a GitHub token` | Add `{host: api.github.com, port: 443}` and release a new version |
| `refused to mint an identity token: the plugin was not approved to sign in with Marmot's identity. Its author adds "workload_identity" to permissions.capabilities in marmot-plugin.yaml, and an administrator approves the new version` | Declare `workload_identity` |
| `refused to mint an identity token: this Marmot has no workload identity issuer for this call, so the pipeline signs in with credentials from its own settings` | Turn on [workload identity](../Configure/workload-identity.md) on the Marmot server |
| An error naming `ErrAmbientCredentials` | The config asks for credentials from the machine. Use a role, keys or a profile file the pipeline names |

## Next steps

- [Plugin manifest reference](plugin-manifest-reference.md#sign-in): every key of a sign-in.
- [Install community plugins](../Configure/install-community-plugins.md): how an administrator sets up a sign-in.
- [Workload identity](../workload-identity.md): how Marmot's identity is issued and trusted.
