---
sidebar_position: 12
title: Language models
---

# Connect language models

Marmot's assistant and agents answer with a language model you connect. A model can run on your own machine with Ollama, on any server that offers the OpenAI-compatible chat completions API, or behind the Anthropic Messages API. Marmot connects out to the model's API, and the model never needs to reach Marmot.

You can connect several models and choose one default for chat and one for agents. With only one model connected, Marmot uses it for both.

## Before you start

- You can manage models in Marmot (`models:manage`). Admins hold it, and every member can see which models are connected (`models:view`).
- `server.encryption_key` is set if the model's API needs a key, because Marmot stores the key encrypted. See the [configuration reference](./index.md). A local server that needs no key works without it.
- The model's API is reachable from the machine or container Marmot runs in.
- The model runs with a context window of at least 32,768 tokens. Below that, the assistant's instructions, tools and conversation no longer fit.

## Connect a model

1. Open **Settings → Models** and select **Add model**.
2. Enter a **Name** people will recognise, such as `Local GPU`.
3. Choose the **Protocol**: **OpenAI-compatible** or **Anthropic-compatible**.
4. Enter the **Base URL**, **Model** and **Context window** for your provider, as described in the sections for [Ollama](#ollama), [an OpenAI-compatible hosted API](#an-openai-compatible-hosted-api) and [Anthropic](#anthropic).
5. Optional: enter an **API key**, **Maximum output tokens**, **Effort** and the **Input price** and **Output price** per million tokens. Marmot uses the prices to estimate what a run cost.
6. Select **Test connection**. Marmot sends the model one short message and shows its answer, or what to check.
7. Select **Add model**.

The API key is write-only. Marmot never shows it again, and editing the model offers to keep, replace or remove it. When you change a model's base URL or protocol, enter the key again, so a key is never sent to a server it was not set for.

### Ollama

Ollama serves models on your own machine. Use these settings:

| Field | Value |
| --- | --- |
| **Protocol** | **OpenAI-compatible** |
| **Base URL** | `http://localhost:11434/v1`, or the address of the machine running Ollama |
| **Model** | The name `ollama list` shows, such as `gpt-oss:20b` |
| **Context window** | The context length Ollama runs the model with, at least `32768` |
| **API key** | Leave empty |

Ollama runs models with a small context window unless told otherwise, so raise it before you connect. Set `OLLAMA_CONTEXT_LENGTH` for the Ollama server, then restart it:

```shell
OLLAMA_CONTEXT_LENGTH=32768 ollama serve
```

To raise it for one model only, set `num_ctx` in a Modelfile and create a model from it:

```text
FROM gpt-oss:20b
PARAMETER num_ctx 32768
```

When you test the connection, Marmot asks Ollama which context window it runs the model with. If it is smaller than the number you entered, the test passes with a warning that long conversations will be cut off.

### An OpenAI-compatible hosted API

Hosted APIs and gateways such as vLLM, LM Studio and LiteLLM offer the same chat completions API. Use these settings:

| Field | Value |
| --- | --- |
| **Protocol** | **OpenAI-compatible** |
| **Base URL** | Where the provider's API starts, usually ending in `/v1`, such as `https://api.openai.com/v1` |
| **Model** | The model name from the provider's documentation |
| **Context window** | The model's context window from the provider's documentation |
| **API key** | A key from the provider |

### Anthropic

Use these settings for Claude models through Anthropic's API, or through a gateway that offers the Anthropic Messages API:

| Field | Value |
| --- | --- |
| **Protocol** | **Anthropic-compatible** |
| **Base URL** | Leave empty for Anthropic's public API, or enter your gateway's address |
| **Model** | The model ID from Anthropic's documentation |
| **Context window** | The model's context window from Anthropic's documentation |
| **API key** | A key from the Claude Console |

Anthropic models accept two more **Effort** levels than OpenAI-compatible ones: **Extra high** and **Maximum**.

## Choose the defaults

Under **Defaults** in **Settings → Models**, choose:

- **Default model for chat**, which answers people in the assistant.
- **Default model for agents**, which runs agents that work on their own.

Each takes effect as soon as you choose it. When you delete a model, any default that named it is cleared.

## Check that it worked

The model's row in **Settings → Models** shows **Passed** under **Last test**. To test it again later, select **Test connection** on its row.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `an API key can only be stored once server.encryption_key is set` | Set `server.encryption_key` and restart Marmot, or leave the key empty for a server that needs none |
| `Marmot needs a context window of at least 32768 tokens` | Raise the context window the server runs the model with, then enter the new number |
| `Marmot could not reach` the base URL | Check the address and that the server is running. When Marmot runs in Docker and Ollama on the host, use `http://host.docker.internal:11434/v1` instead of `localhost` |
| `The server refused the API key` | Check the key, and that it may use the model you entered |
| `The server does not know this model or path` | Check the model name, and that the base URL ends where the API starts, often `/v1` |
| `The model did not answer within 2 minutes` | A local server may still be loading the model. Wait for it to load, then test again |
| A warning that the server runs the model with a smaller context window | Raise `num_ctx` or `OLLAMA_CONTEXT_LENGTH`, or lower **Context window** to match |

## Next steps

- [Configuration reference](./index.md) for `server.encryption_key`
- [Access control](./access-control.md) to choose who can manage models
