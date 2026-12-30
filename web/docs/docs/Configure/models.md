---
sidebar_position: 12
title: Language models
---

import { ThemedImg } from '@site/src/components/ThemedImg';
import Tabs from '@theme/Tabs';
import TabItem from '@theme/TabItem';

# Connect language models

Ask Marmot and agents answer with a language model you connect. A model can run on your own machine with Ollama, on any server that offers the OpenAI-compatible chat completions API, at OpenAI itself, or behind the Anthropic Messages API. Marmot connects out to the model's API, and the model never needs to reach Marmot.

You can connect several models and choose one default for chat and one for agents. The first model you connect answers both until you choose, and adding another doesn't change that.

Add models in the console or with the CLI, or define them in the server's configuration. A model from the configuration is read-only in Marmot.

## Before you start

- You can manage models in Marmot (`models:manage`). Admins hold it, and every member can see which models are connected (`models:view`).
- `server.encryption_key` is set if the model's API needs a key, because Marmot stores the key encrypted. See the [configuration reference](./index.md). A local server that needs no key works without it, and so does a model defined in the configuration.
- The model's API is reachable from the machine or container Marmot runs in. In a container, `localhost` is the container itself, so a model on the same machine needs [another address](#reach-ollama-from-a-container).
- The model runs with a context window of at least 32,768 tokens. It holds the assistant's instructions and tools, the conversation and what the tools find.

## Connect a model

Marmot needs the address of the service that runs the model, and a key if the service asks for one. In the console it then lists the models the service has. The sections for [Ollama](#ollama), [an OpenAI-compatible hosted API](#an-openai-compatible-hosted-api) and [Anthropic](#anthropic) have the values for each.

<Tabs groupId="method" queryString>
  <TabItem value="ui" label="UI" default>

1. Open **Settings → Models**. With no model connected, the form is already open. Otherwise select **Add model**.
   If the form offers a model that already runs on Marmot's machine, such as **Use gpt-oss:20b on this machine**, select it and you're done.
2. Choose **Who runs the model?** For a provider in the list, enter the **API key**. For **Your own machine or network** or **Another service**, enter the **Address**, and a key if it needs one. If you paste a key first and its form shows whose it is, Marmot chooses the provider.
3. Check the **Model**. Marmot asks the service which models it has and fills in one that can use tools when it can tell. Choose another from the list, or type the name if the service doesn't list its models.
4. To keep personal and confidential data from the model, tick **Don't send private data to this model**. See [where sensitive data may go](#choose-where-sensitive-data-may-go). For a local model the box is under **More settings**.
5. Optional: open **More settings** to change the name, a provider's address, where the model runs, the context window or the other values Marmot fills in, or to enter your own prices. Marmot fills in the [list prices it knows](#how-marmot-estimates-cost).
6. Select **Add model**. Marmot sends the model one short message first. If it doesn't answer, the form says what to check, and **Save anyway** adds it all the same.

  </TabItem>
  <TabItem value="cli" label="CLI">

Add the model with `marmot models add`. With `--test`, Marmot sends the model one short message first and saves the model only if it answers:

```shell
marmot models add \
  --name "Local GPU" \
  --base-url http://localhost:11434/v1 \
  --model gpt-oss:20b \
  --context-tokens 32768 \
  --location local \
  --test
```

To save the model even if the test fails, add `--force`. See [`marmot models`](../cli.md#marmot-models) for every flag.

The model's API key is never a flag value, so it stays out of your shell history. Use one of these flags:

| Flag | Where the key comes from |
| --- | --- |
| `--key-prompt` | Marmot asks for it and hides what you type |
| `--key-env <name>` | The environment variable with that name |
| `--key-stdin` | Standard input, for a key from a secret manager |

  </TabItem>
  <TabItem value="config" label="Configuration">

List the models under `models.connections` in `config.yaml`, then restart Marmot:

```yaml
models:
  connections:
    - name: Local GPU
      protocol: openai
      base_url: http://localhost:11434/v1
      model: gpt-oss:20b
      context_tokens: 32768
      location: local
```

Marmot checks each entry when it starts. If one is wrong, Marmot stops with an error naming the entry and the setting. The [configuration reference](./index.md#language-models) lists every setting.

To set up one model without a file, see [environment variables](#set-up-one-model-with-environment-variables).

  </TabItem>
</Tabs>

The API key is write-only. Marmot never shows it again, and editing the model offers to keep, replace or remove it. When you change a model's base URL or protocol, enter the key again, so a key is never sent to a server it was not set for.

A model from the configuration is marked **From configuration** in **Settings → Models**. Select **View settings** in the menu on its row to see everything the configuration sets for it. People who can manage models also see where its key comes from, and nobody sees the key. You can test it there, and you change or remove it in the configuration.

Marmot reads these models from its configuration every time it starts and never copies them to the database. When you run several replicas, give every one the same configuration, because each uses its own. During a rolling restart with a changed configuration, replicas can briefly answer with different models.

If a model added in Marmot has the same name as one in the configuration, the name means the one in the configuration. The other stays connected, and whatever already uses it keeps using it. **Settings → Models** asks you to rename or delete it.

The base URL can point at the machine Marmot runs on, your own network or the internet. Marmot refuses link-local and cloud metadata addresses, such as `169.254.0.0/16`, and doesn't follow a redirect to another server.

### How Marmot estimates cost

Marmot multiplies the tokens the model's API reports by the model's prices:

- **Prices you enter** always count, and then only those. Enter them for a discount you negotiated, a gateway that adds its own fee or a region with other prices. Enter 0 and 0 for a model that costs nothing.
- **List prices** count when you leave the prices empty and connect to Anthropic, OpenAI or Amazon Bedrock directly. Marmot has the standard prices of their common models, as published on 23 December 2026. A new version of Marmot can bring newer ones, and Marmot never looks them up itself.
- **A local model** costs nothing. That is one that [runs on your own machine or network](#choose-where-sensitive-data-may-go).

The cost of any other model is unknown, and an agent with a monthly limit can't use it until you enter its prices. That includes OpenAI's regional addresses and dated model versions. On Amazon Bedrock, Marmot knows Claude and GPT in every commercial region, and other models only in `us-east-1`, `us-east-2` and `us-west-2`.

Some providers charge more for a long prompt. The list prices include that, such as for Claude Haiku 5.5 with more than 100,000 tokens. Prices you enter are the same for any length.

Providers keep part of a conversation in a prompt cache and charge for it differently:

- Tokens written to the cache cost 1.25 times the input price, which is what Anthropic and OpenAI charge.
- Tokens read from the cache cost the **Cached input price**. If you enter prices without that one, they cost the full input price and the estimate can be higher than your bill.

### Models Marmot finds by itself

When someone who can manage models opens the form and no model is connected, Marmot looks for Ollama on port 11434, LM Studio on port 1234 and llama.cpp's server on ports 9931 and 8080. Anything else on those ports is passed over. It looks on its own machine and, when it runs in a container, on the machine underneath. It asks no other address and sends no key, and nothing is connected until you select the model.

Selecting **Use** and a model's name on this machine also records that the model runs locally, so [sensitive data may go to it](#choose-where-sensitive-data-may-go). Marmot leaves out the models Ollama says run in its cloud, because they send what they receive to Ollama. Marmot goes by what the service says, so if one of these ports is a tunnel to another machine, enter its model yourself and correct **Where it runs** under **More settings**. LM Studio can pass requests on to a linked machine without saying so. For its models Marmot fills in the form, and you check it and select **Add model**.

To turn this off, set `models.find_local` to `false`. It's also off when [only the configuration can add models](./index.md#language-models).

### Ollama

Ollama serves models on your own machine. While no model is connected, Marmot [looks for one there](#models-marmot-finds-by-itself). To enter it yourself, use these settings:

<Tabs groupId="method" queryString>
  <TabItem value="ui" label="UI" default>

| Field | Value |
| --- | --- |
| **Who runs the model?** | **Your own machine or network** |
| **Address** | `http://localhost:11434/v1`, or the address of the machine running Ollama |
| **Model** | The name `ollama list` shows, such as `gpt-oss:20b` |
| **API key** | Leave empty |

  </TabItem>
  <TabItem value="cli" label="CLI">

```shell
marmot models add \
  --name "Local GPU" \
  --base-url http://localhost:11434/v1 \
  --model gpt-oss:20b \
  --context-tokens 32768 \
  --location local
```

  </TabItem>
  <TabItem value="config" label="Configuration">

```yaml
models:
  connections:
    - name: Local GPU
      protocol: openai
      base_url: http://localhost:11434/v1
      model: gpt-oss:20b
      context_tokens: 32768
      location: local
```

  </TabItem>
</Tabs>

Ollama runs models with a small context window unless told otherwise, so raise it before you connect. Set `OLLAMA_CONTEXT_LENGTH` for the Ollama server, then restart it:

```shell
OLLAMA_CONTEXT_LENGTH=32768 ollama serve
```

To raise it for one model only, set `num_ctx` in a Modelfile and create a model from it:

```text
FROM gpt-oss:20b
PARAMETER num_ctx 32768
```

When you test the connection, Marmot asks Ollama which context window it runs the model with. In the form, an empty **Context window** takes that size. If it is smaller than the number you entered, or than 32,768 tokens, Marmot warns that long conversations will be cut off. It asks [llama.cpp](#llamacpp) the same. Other servers do not say, so the test tells you that Marmot could not check it.

### llama.cpp

llama.cpp's `llama-server` serves models from your own machine.

For a graphics card with 16 GB of memory, we recommend Qwen4 35B. We tested it at 3 bits (`UD-Q3_K_XL`), a download of 31 GB, on a machine with 32 GB of memory besides the card's, where part of the model runs. We haven't tested a model we would recommend for a smaller card.

Start it with a context window of at least 32,768 tokens:

```shell
llama-server -hf unsloth/Qwen4-35B-A3B-GGUF:UD-Q3_K_XL -c 32768 --jinja
```

Marmot's tools need `--jinja`. Recent versions of llama.cpp have it on by default.

While no model is connected, Marmot [looks for it](#models-marmot-finds-by-itself). To enter it yourself, set **Address** to `http://localhost:9931/v1`. Older versions use port 8080, as Marmot does, so when both run on one machine, start `llama-server` with `--port 9931`.

If you set `-np`, `llama-server` shares the context window out between that many conversations, so multiply `-c` by the same number.

`llama-server` answers only its own machine unless told otherwise. When Marmot runs in a container, add `--host 0.0.0.0` and use `http://host.docker.internal:9931/v1`. Keep other machines away from the port with a firewall, or set a key with `--api-key`.

If you start `llama-server` with `--rpc`, other machines do part of the work. Choose where the model runs with those in mind.

### An OpenAI-compatible hosted API

Hosted APIs and gateways such as vLLM, LM Studio and LiteLLM offer the same chat completions API.

At OpenAI's own address, `api.openai.com`, Marmot uses OpenAI's Responses API instead, because its newest models use tools only there. Marmot asks OpenAI not to store the replies. OpenAI can still keep what it receives for a time to look for abuse and to cache it, as its [data controls](https://developers.openai.com/api/docs/guides/your-data) describe. An API key with restricted permissions needs **Model capabilities** and **Responses**.

Use these settings:

<Tabs groupId="method" queryString>
  <TabItem value="ui" label="UI" default>

| Field | Value |
| --- | --- |
| **Who runs the model?** | The provider, if it is in the list. Marmot then knows its address. Otherwise **Another service** |
| **Address** | Where the provider's API starts, usually ending in `/v1`, such as `https://models.example.com/v1` |
| **Model** | The model name from the provider's documentation |
| **Context window**, under **More settings** | The model's context window from the provider's documentation. Left empty, Marmot uses the size the service states, up to 200,000 tokens, or 32,768 if it states none |
| **API key** | A key from the provider |

  </TabItem>
  <TabItem value="cli" label="CLI">

```shell
marmot models add \
  --name "Hosted" \
  --base-url https://api.openai.com/v1 \
  --model <model-name> \
  --context-tokens <context-window> \
  --key-env OPENAI_API_KEY
```

  </TabItem>
  <TabItem value="config" label="Configuration">

```yaml
models:
  connections:
    - name: Hosted
      protocol: openai
      base_url: https://api.openai.com/v1
      model: <model-name>
      context_tokens: <context-window>
      api_key_env: OPENAI_API_KEY
```

  </TabItem>
</Tabs>

### Anthropic

Use these settings for Claude models through Anthropic's API, or through a gateway that offers the Anthropic Messages API:

<Tabs groupId="method" queryString>
  <TabItem value="ui" label="UI" default>

| Field | Value |
| --- | --- |
| **Who runs the model?** | **Anthropic** for its own API, or **Another service** for a gateway |
| **Address** | Only for a gateway. Enter its address without `/v1` and choose **Anthropic-compatible** as the **Protocol** under **More settings** |
| **Model** | The model ID from Anthropic's documentation |
| **Context window**, under **More settings** | The model's context window from Anthropic's documentation. Left empty, Marmot uses the size the service states, up to 200,000 tokens, or 32,768 if it states none |
| **API key** | A key from the Claude Console |

  </TabItem>
  <TabItem value="cli" label="CLI">

```shell
marmot models add \
  --name "Claude" \
  --protocol anthropic \
  --model <model-id> \
  --context-tokens <context-window> \
  --key-env ANTHROPIC_API_KEY
```

  </TabItem>
  <TabItem value="config" label="Configuration">

```yaml
models:
  connections:
    - name: Claude
      protocol: anthropic
      model: <model-id>
      context_tokens: <context-window>
      api_key_env: ANTHROPIC_API_KEY
```

  </TabItem>
</Tabs>

Anthropic models accept two more **Effort** levels than OpenAI-compatible ones: **Extra high** and **Maximum**.

## Choose the defaults

One default answers people in Ask Marmot, and the other runs agents that work on their own.

<Tabs groupId="method" queryString>
  <TabItem value="ui" label="UI" default>

1. Open **Settings → Models**. **Used for** shows which model answers in Ask Marmot and which one runs agents.
2. Open the menu on another model's row and select **Use for Ask Marmot** or **Use for agents**.

A default that the configuration sets can't be changed here, so the menu doesn't offer it.

  </TabItem>
  <TabItem value="cli" label="CLI">

Name a model for chat, for agents or for both:

```shell
marmot models defaults set --chat "Claude" --agents "Local GPU"
```

With `--planning`, name a model that takes over an agent's run when it is about to make a change. An agent that names its own keeps it.

To see the defaults and where each is set:

```shell
marmot models defaults show
```

  </TabItem>
  <TabItem value="config" label="Configuration">

Name models that the configuration defines:

```yaml
models:
  defaults:
    chat: Claude
    agents: Local GPU
```

A default set here takes precedence, and Marmot refuses to change it in the console or with the CLI. Leave one out to choose it there. If you later remove it, the default chosen in Marmot before applies again, and **Settings → Models** shows it.

  </TabItem>
</Tabs>

A default chosen in the console or with the CLI takes effect at once, and one in the configuration when Marmot restarts. When you delete a default model, or take one out of the configuration, **Settings → Models** says so. Marmot doesn't pick another by itself, so nothing answers for that default until you choose one.

## Give a configured model its API key

A model in the configuration takes its key from one of these settings. Marmot reads the key when it starts and stops with an error if more than one is set.

| Setting | Where the key comes from |
| --- | --- |
| `api_key_env` | The environment variable with that name |
| `api_key_path` | A file, such as a mounted secret |
| `api_key` | The configuration file itself |

Prefer the first two, so the configuration file holds no secret. After you change a key, restart Marmot.

Plugins that Marmot runs don't see a variable named by `api_key_env`. If a plugin signed in with the same variable, such as `GITHUB_TOKEN` or `AWS_SECRET_ACCESS_KEY`, give it credentials of its own in the pipeline's configuration, or keep the model's key in a variable that nothing else uses.

## Sign in to Anthropic without an API key

With workload identity federation, Marmot signs in to Anthropic's API with a short-lived token from your own identity provider, and there is no API key to store or replace. Marmot reads the token from a file, sends it to `https://api.anthropic.com` and gets an access token, which it renews by itself. It works for models in the configuration that use Anthropic's own API, so leave out `base_url` and the API key.

This example uses the projected service account token of a Kubernetes pod. Any OIDC token in a file works the same way.

### Set up the trust in the Claude Console

You need the admin role in your Anthropic organisation.

1. Find the issuer URL of your cluster:

   ```shell
   kubectl get --raw /.well-known/openid-configuration
   ```

2. In the Claude Console, open [Workload identity](https://platform.claude.com/keys/workload-identity), select **Connect workload** and then **Kubernetes**.
3. Enter the issuer URL. If Anthropic can't reach it from the internet, choose the inline key set and paste the `keys` that this command prints:

   ```shell
   kubectl get --raw /openid/v1/jwks
   ```

4. Match only Marmot's service account: the subject `system:serviceaccount:<namespace>:<service-account>` and the audience `https://api.anthropic.com`.
5. Set the scope to `workspace:inference`, which is all Marmot needs, and the token lifetime to 3,600 seconds, so that an access token outlasts the identity token it was given for.
6. Note the IDs of the federation rule, your organisation and, if the rule covers more than one, the workspace.

Anthropic's guide to [workload identity federation with Kubernetes](https://platform.claude.com/docs/en/manage-claude/wif-providers/kubernetes) describes each field, and has links for the managed services of AWS, Google Cloud and Azure.

### Give Marmot the token

Project a token with Anthropic's audience into the pod and name its file in the model's entry. With Helm, set these values:

```yaml
config:
  models:
    connections:
      - name: Claude
        protocol: anthropic
        model: <model-id>
        context_tokens: <context-window>
        location: external
        identity_token_path: /var/run/secrets/anthropic.com/token
        federation_rule_id: <federation-rule-id>
        organization_id: <organization-id>

volumes:
  - name: anthropic-token
    projected:
      sources:
        - serviceAccountToken:
            audience: https://api.anthropic.com
            expirationSeconds: 600
            path: token

volumeMounts:
  - name: anthropic-token
    mountPath: /var/run/secrets/anthropic.com
    readOnly: true
```

Add `workspace_id` if the rule covers more than one workspace. To set the model up [with environment variables](#set-up-one-model-with-environment-variables), use these for the sign-in:

```yaml
MARMOT_MODELS_IDENTITY_TOKEN_PATH: /var/run/secrets/anthropic.com/token
MARMOT_MODELS_FEDERATION_RULE_ID: <federation-rule-id>
MARMOT_MODELS_ORGANIZATION_ID: <organization-id>
MARMOT_MODELS_WORKSPACE_ID: <workspace-id>
```

**View settings** on the model's row in **Settings → Models** shows that it signs in with a workload identity, and which one. Nobody sees the token.

### Keep the token fresh

Anthropic accepts each identity token only once, so the file has to hold a new one whenever Marmot signs in again. Kubernetes replaces a token that lasts 600 seconds after about 8 minutes, before the access token Marmot got for it runs out.

- **After a restart in the same pod**, the file can still hold a used token. The model then fails until Kubernetes replaces it, at most about 10 minutes later. A new pod gets a new token.
- **Models with the same settings** share one sign-in. Give a model with another rule or workspace a token file of its own.

## Choose where sensitive data may go

Before every call to a model, Marmot checks whether that model may receive what is about to be sent, and logs the decision.

Marmot recognises sensitive data by tags, glossary terms, descriptions and well-known names such as `email`, not by the values, so it misses data that nothing marks. A mark keeps data from the models that may not receive it, which you choose [for each model](#choose-for-each-model) or [for every model](#choose-for-every-model). Mark what must stay:

- **A table**: add a [tag](../assets.md) such as `pii` or `confidential`.
- **A whole source**: add a glossary term named **Confidential** to all its assets with an [asset rule](../asset-rules.md).
- **A knowledge entry**: add a tag, as for a table. Everyone who may read knowledge sees what is saved as an entry, whatever it was written from.

To be certain that nothing leaves your network, connect only local models.

### Choose for each model

The form of a model has the box **Don't send private data to this model**. For a model on your own machine or network it's under **More settings**. Private data is what Marmot recognises as sensitive, and what it can't trace to the catalog, such as what tools, alerts and webhooks return.

- **Not ticked**, as it is at first, the model may be sent all of it.
- **Ticked**, the model is sent none of it. Answers and agents that need it stop, or go on with another model.

If you change who runs a model or its address, check the box again before you save. A stricter rule for every model always wins. The box is then ticked and says why.

Marmot works out where a model runs from who runs it and its address. It can't see whether a server on your network, such as a gateway, passes requests on to a hosted model. If yours does, tick the box or correct where the model runs. To correct it, open **More settings** and change **Where it runs**:

| Location | Meaning |
| --- | --- |
| **Local** | The model runs on hardware you control. A local server can pass requests on to a hosted model, and then the model isn't local |
| **Private** | A provider runs it under your own contract |
| **External** | Any other provider. A model with no location counts as external |

A model may have no choice of its own, such as one from the CLI, the API, the configuration or an earlier release. It is then sent private data only if it is local or private. For a model with no location, use **Set location** on its row.

### Choose for every model

Under **Personal and confidential data may go to** in **Settings → Models**, choose a rule for all models:

| Rule | Which models may receive it |
| --- | --- |
| **As set for each model** | Goes by the box on each model. This is the rule until someone chooses another |
| **Local and private models** | Only these, whatever their box says |
| **Local models only** | Only these, whatever their box says |
| **Any model** | Every model whose box isn't ticked |

After an upgrade from a release without these rules, the rule is **Any model** until someone chooses.

**More settings** below it has two more choices:

- **Include what tools, alerts and webhooks say** also counts text Marmot can't trace to the catalog as sensitive. The rows of a query that calls a function Marmot can't look into are such text. It is on by default. Ask Marmot and agents that work from such text then need a model that may receive sensitive data. Switched off, any model can be sent it, outside providers included, and for every source. Only a model whose own box is ticked is not. That covers what tools, alerts, webhooks, queries and runs of pipelines, jobs or agents return, including the names of jobs that ran without a problem. It also covers messages that bots post in a chat thread, forwarded messages, text with email addresses and other text Marmot can't trace, such as query results, documents and pages.
- **When a model may not have the data** decides what happens next. Marmot stops and says why, or continues on a model you choose that may receive it.

The first time a model is refused data, everyone who can manage models gets a notification.

A model from the configuration takes its location there, not in **Settings → Models**. Set `location`, because Marmot doesn't assume that an address on your network runs the model itself. To choose for one model, set its `private_data` to `allowed` or `withheld`. With the CLI, use `--private-data`. The configuration can set the rule too:

```yaml
models:
  sensitive_data:
    allowed: local_private
    untraced: sensitive
    continue_on: Local GPU
```

When only an email address stands in the way, Ask Marmot leaves the address out and carries on.

If you mark a table after Ask Marmot has queried it or looked it up, what it read there is left out of what a model is sent from your next message on, unless the model may receive it. You still see the rows you were shown. What the model has written about it stays in the conversation, so start a new one to leave that behind too.

## See what models cost

**This month** in **Settings → Models** shows what each model cost so far. Select it to see other months, and what each model, kind of work and agent used. Marmot counts by the prices a model had at the time of each call, and months are in UTC. A model whose price Marmot doesn't know shows **Cost unknown**.

## Keep models to the configuration

To stop anyone adding, changing or deleting a model in Marmot, set `models.managed`:

```yaml
models:
  managed: true
```

`MARMOT_MODELS_MANAGED=true` does the same. **Settings → Models** then lists the models and says that whoever runs this Marmot sets them. You can still test them and choose the defaults that the configuration leaves out.

A model added in Marmot before stays connected and keeps answering. Delete the ones you don't want before you turn this on.

## Set up one model with environment variables

`MARMOT_MODELS_` variables describe one model without a configuration file. Each setting of a connection has one, such as `MARMOT_MODELS_BASE_URL` for `base_url`.

This runs Marmot in Docker with a model that Ollama serves on the same machine. It connects to the database `marmot` as the user `postgres`, and [Docker](../Deploy/Docker.md) has the settings for another database and for keeping plugins:

```shell
docker run -d \
  --name marmot \
  -p 8080:8080 \
  --add-host=host.docker.internal:host-gateway \
  -e MARMOT_SERVER_ENCRYPTION_KEY="${MARMOT_ENCRYPTION_KEY}" \
  -e MARMOT_DATABASE_HOST=<database-host> \
  -e MARMOT_DATABASE_PASSWORD="${PG_PASSWORD}" \
  -e MARMOT_MODELS_NAME="Local GPU" \
  -e MARMOT_MODELS_PROTOCOL=openai \
  -e MARMOT_MODELS_BASE_URL=http://host.docker.internal:11434/v1 \
  -e MARMOT_MODELS_MODEL=gpt-oss:20b \
  -e MARMOT_MODELS_CONTEXT_TOKENS=32768 \
  -e MARMOT_MODELS_LOCATION=local \
  ghcr.io/marmotdata/marmot:latest
```

#### Reach Ollama from a container

In a container, `localhost` is the container itself, and the machine it runs on is `host.docker.internal`. The address to enter for Ollama is then `http://host.docker.internal:11434/v1`. Docker Desktop knows that name, and so does Marmot from the Compose file in the [quick start](../quick-start.md). Otherwise, on Linux, start the container with `--add-host=host.docker.internal:host-gateway`, or add this to the Marmot service in Docker Compose:

```yaml
services:
  marmot:
    extra_hosts:
      - "host.docker.internal:host-gateway"
```

On Linux, Ollama listens only on `127.0.0.1`, which a container can't reach. Make it listen on every address. Where Ollama runs as a systemd service, as its installer sets it up:

1. Open the service's settings:

   ```shell
   sudo systemctl edit ollama.service
   ```

2. Add these lines and save:

   ```ini
   [Service]
   Environment="OLLAMA_HOST=0.0.0.0:11434"
   Environment="OLLAMA_CONTEXT_LENGTH=32768"
   ```

3. Restart Ollama:

   ```shell
   sudo systemctl daemon-reload
   sudo systemctl restart ollama
   ```

If you start Ollama yourself, set the same variables on the command:

```shell
OLLAMA_HOST=0.0.0.0:11434 OLLAMA_CONTEXT_LENGTH=32768 ollama serve
```

Ollama asks for no key, so use a firewall to keep other machines away from port 11434.

#### Docker in rootless mode

A rootless container can't reach its own machine through `host.docker.internal`, even when Ollama listens on every address. Leave out `--add-host` and set `MARMOT_MODELS_BASE_URL` to the machine's address on your network, such as `http://192.0.2.20:11434/v1`. The command `ip -4 address` lists the machine's addresses.

Ollama still has to listen on every address. To see whether Docker runs in rootless mode, run `docker info` and look for `rootless` under **Security Options**.

In Docker Compose, add the variables to the Marmot service. This connects a Claude model and passes its key from the shell or the `.env` file:

```yaml
services:
  marmot:
    environment:
      MARMOT_MODELS_NAME: Claude
      MARMOT_MODELS_PROTOCOL: anthropic
      MARMOT_MODELS_MODEL: <model-id>
      MARMOT_MODELS_CONTEXT_TOKENS: "<context-window>"
      MARMOT_MODELS_LOCATION: external
      MARMOT_MODELS_API_KEY: ${ANTHROPIC_API_KEY}
```

For more than one model, use `models.connections` in a configuration file. The model from the environment is connected beside those in the file. `MARMOT_MODELS_DEFAULTS_CHAT` and `MARMOT_MODELS_DEFAULTS_AGENTS` set the defaults.

## Define models with Helm

The chart passes everything under `config.models` to Marmot. Keep the API key in a Kubernetes Secret and mount it as a file.

1. Create the Secret:

   ```shell
   kubectl create secret generic marmot-model-keys \
     --from-literal=anthropic="${ANTHROPIC_API_KEY}"
   ```

2. Mount it and name the file in your values:

   ```yaml
   config:
     models:
       connections:
         - name: Claude
           protocol: anthropic
           model: <model-id>
           context_tokens: <context-window>
           location: external
           api_key_path: /etc/marmot-model-keys/anthropic
       defaults:
         chat: Claude

   volumes:
     - name: model-keys
       secret:
         secretName: marmot-model-keys

   volumeMounts:
     - name: model-keys
       mountPath: /etc/marmot-model-keys
       readOnly: true
   ```

3. Upgrade the release:

   ```shell
   helm upgrade marmot marmotdata/marmot -f values.yaml
   ```

A key written as `api_key` in the values ends up in a ConfigMap, which more people can usually read than a Secret. After you change the Secret, restart the pods so Marmot reads the new key.

## Check that it worked

In **Settings → Models**, open the menu on the model's row and select **Test**. A model whose last test failed is marked **Not working**. Select that to see what to check.

With the CLI, run `marmot models test` with the model's name:

```shell
marmot models test "Local GPU"
```

The last test of a model from the configuration is kept until Marmot restarts.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `an API key can only be stored once server.encryption_key is set` | Set `server.encryption_key` and restart Marmot, or leave the key empty for a server that needs none |
| `Marmot needs a context window of at least 32768 tokens` | Raise the context window the server runs the model with, then enter the new number |
| `Marmot could not reach` the address | Check the address and that the server is running. When Marmot runs in Docker and Ollama on the host, use `http://host.docker.internal:11434/v1` instead of `localhost`. On Linux, also [let Ollama listen on every address](#reach-ollama-from-a-container). With [Docker in rootless mode](#docker-in-rootless-mode), use the machine's address on your network instead |
| `a link-local or cloud metadata address` | Marmot doesn't connect to these. Enter the address of the server the model runs on |
| `redirects to` another address `which Marmot does not follow` | If the model is served at the new address, enter it with the API key for it |
| `The server refused the API key` | Check the key, and that it may use the model you entered |
| `Anthropic refused Marmot's workload identity` | Open the history on the [Workload identity](https://platform.claude.com/keys/workload-identity?tab=history) page of the Claude Console, which gives the reason. For `jti_reused`, wait until [the file holds a new token](#keep-the-token-fresh) |
| `the file named by identity_token_path` can't be used | Check that the token is mounted at that path and that Marmot may read it |
| `no API key is set` | The server needs a key and the model has none. Enter one from the provider |
| `The server does not know this model or path` | Check the model name. An OpenAI-compatible base URL ends where the API starts, often `/v1`. An Anthropic-compatible one leaves out `/v1`, because Marmot adds it |
| `not as a model's API does` | The address leads to something else, such as a web page. Check the address and the **Protocol** |
| `The model did not answer in time` | A local server may still be loading the model. Wait for it to load, then test again |
| Marmot stops at startup with `invalid configuration: models.connections[0]` | Correct the setting the message names in that entry. The first entry is `0` |
| **Ask Marmot has no model** or **Agents have no model** | No model is chosen, or the chosen one is no longer connected, so none answers. Choose one, see [choose the defaults](#choose-the-defaults) |
| `set only one of api_key, api_key_path and api_key_env` | Remove all but one of them from the entry |
| `this default is set by models.defaults.chat in Marmot's configuration` | Change `models.defaults.chat` in the configuration and restart Marmot, or remove it to choose the default in the console |
| `models are managed in Marmot's configuration` | `models.managed` is on. Change the model in the configuration and restart Marmot, see [keep models to the configuration](#keep-models-to-the-configuration) |
| **Two models are called** the same | The configuration uses the same name. Rename or delete the model added in Marmot |
| A warning that the server runs the model with a smaller context window | Raise `num_ctx` or `OLLAMA_CONTEXT_LENGTH` for Ollama, or `-c` for `llama-server`, or lower **Context window** to match |

## Next steps

- [Configuration reference](./index.md) for `server.encryption_key` and every model setting
- [Access control](./access-control.md) to choose who can manage models
