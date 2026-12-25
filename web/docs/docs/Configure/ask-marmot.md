---
sidebar_position: 13
title: Set up Ask Marmot
description: Turn on Marmot's assistant by connecting a language model, then choose how long conversations are kept and who can use it.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Set up Ask Marmot

Turn on [Ask Marmot](../ask-marmot.md), the assistant built into Marmot, by connecting a language model. Marmot connects out to the model's API, and the model never connects to Marmot.

## Before you start

- You can manage models (`models:manage`). The `admin` role holds it.
- You have a model to connect: one on your own network, such as with Ollama, or a hosted API. It runs with a context window of at least 32,768 tokens.
- `server.encryption_key` is set if the model's API needs a key, because Marmot stores the key encrypted. See the [configuration reference](index.md).
- You know whether your data may go to that model. [What is sent to the model](../ask-marmot.md#what-is-sent-to-the-model) lists what it receives.

## Connect a model

Until a model is connected, Ask Marmot offers the way to add one:

<ThemedImg
  lightSrc="/img/ask-marmot-no-model-light.png"
  darkSrc="/img/ask-marmot-no-model-dark.png"
  alt="The Ask Marmot panel saying No model connected, with a Connect a model button"
  size="dialog"
/>


1. Select **Connect a model**.
2. If Marmot offers a model that already runs on its machine, select it. Otherwise enter the key and the address of the service that runs the model, or only the key for Anthropic, OpenAI or OpenRouter, and check the model Marmot fills in. [Language models](models.md#connect-a-model) has the values for Ollama, OpenAI-compatible APIs and Anthropic.
3. Select **Add model**. Marmot tests the model, adds it and takes you back to your question.

Ask Marmot works from the next message, with no restart. Small local models make more mistakes than large ones, so ask a few questions you know the answers to before you invite others.

## Choose the model that answers

The first model you connect answers until you choose another, and adding more doesn't change that. To choose, open **Settings → Models**, open the menu on the model's row and select **Use for Ask Marmot**.

If you delete the model that answers while several others are connected, Ask Marmot shows **Choose a model for chat** and answers nothing until you choose one.

A new default also applies to conversations already under way, and the new model [receives what was said in them](../ask-marmot.md#which-model-answers).

## Choose how long conversations are kept

Changing this needs `assistant:manage`, which the `admin` role holds.

1. Open **Settings → Models**, then **More settings** at the bottom of the page.
2. Under **Keep conversations for**, enter the days to keep them, from 1 to 365. The default is 30. Marmot saves it when you leave the field.

The days count from the last message in each conversation. Marmot deletes old conversations about once an hour, so a shorter time soon removes existing ones. They can't be restored.

## Choose who can use it

Using Ask Marmot needs `assistant:use`, which the built-in `admin` and `user` roles hold. Built-in roles can't be edited, so give people a copy of `user` without it. This needs `roles:manage`, `users:manage` and, for the default role, `sso:manage`.

1. Open **Settings → Roles** and select `user`.
2. Open the menu at the top of the page and select **Duplicate role**.
3. Enter a name, such as `user-no-assistant`.
4. On the **JSON** tab, remove `assistant:use` from `permission_keys`, then select **Create role**.
5. In **Settings → Members**, give people the new role in place of `user`. Someone who holds both roles can still use Ask Marmot.
6. Optional: under **Settings → Authentication → New members**, make the new role the **Default role**.

People without the permission still see **Ask Marmot** in the top bar. It tells them they don't have access.

What Ask Marmot can do for someone follows from their other roles. To let people ask questions of the data, give them a role with `assets:query`. See [users, roles and access](access-control.md).

## Check that it worked

Open **Ask Marmot** and ask "What can Marmot do?". An answer appears with the model's name under it.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| "No model connected" | [Connect a model](#connect-a-model). |
| "Choose a model for chat" | Models are connected, but none is the default. [Choose the model that answers](#choose-the-model-that-answers). |
| "You don't have access to Ask Marmot" | Your role lacks `assistant:use`. Ask an administrator. |
| "The connected model doesn't have room for Marmot's instructions." | Raise the context window the server runs the model with, then update **Context window** in **Settings → Models**. A lower **Maximum output tokens** also leaves more room. |
| A message that starts with "Marmot could not reach" or "The server" | The model did not answer. The message says why, in the words of **Test** in **Settings → Models**. See [fix connection errors](models.md#troubleshooting). |
| "Ask an administrator to check the model in Settings." | The model did not answer. Someone who can manage models sees the full reason. |
| "Marmot couldn't finish that answer. Try again." | The model answered, but not in a form Marmot can use. If it happens often, use a larger model. |
| "Marmot could not trace 1,255 to anything it read" | The model gave a figure that matches nothing it looked up. Compare it with the query card, or ask again and name the table. If it happens often, use a larger model. |
| "Marmot could not get this figure because" | No query worked, nothing else Marmot read gives figures and the model still gave one. The message says why the query failed and what to do. |
| "The model wrote out a lookup instead of an answer." | Ask again. If it happens often, use a larger model. |
| "Marmot is busy. Try again in a minute." | The model's API is over its rate limit. Wait, or raise the limit with your provider. |
| "The model reached the most it can write at once before it finished." | Ask for one thing at a time, or raise **Maximum output tokens** for the model in **Settings → Models**. |
| "The model asked for a lookup in a form its own server could not read" | The model wrote a broken request twice in a row. Ask again. If it happens often, use a larger model. |
| "That took too many steps, so Marmot stopped. Try a narrower question." | Ask about fewer things at once. If it happens often, use a larger model. |
| "This looks like it holds a password or key." | Marmot takes out only the password of a connection you paste. The rest of the message was sent to your model as you wrote it. If the credential is real, change it, then delete the conversation. Enter credentials on the page for a [new pipeline](../Plugins/index.md) and not in the chat. |
| Ask Marmot can't find something you know exists | Check that the person asking can open it in **Discover**, then ask for it by its exact name. |
| Ask Marmot can't query a source | The person needs `assets:query`, and the source needs [querying turned on](../query-data.md#turn-on-querying-for-a-source). |

## Next steps

- [Ask Marmot](../ask-marmot.md): what it can answer and change, and what the model receives.
- [Language models](models.md): connect more models and fix connection errors.
- [Users, roles and access](access-control.md): roles and the permissions they grant.
