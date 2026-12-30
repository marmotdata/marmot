---
title: Set up chat bots in the configuration
description: Define Marmot's Slack, Discord and Telegram bots in a configuration file, with Docker environment variables or with Helm.
---

# Set up chat bots in the configuration

Define the bots people ask Marmot through in the server's configuration, so every install starts with them. Create the bot first: [Slack](../Chat/slack.md), [Discord](../Chat/discord.md) and [Telegram](../Chat/telegram.md) say where its tokens come from. Marmot connects out to the chat service, which never connects to Marmot.

A bot from the configuration is read-only in **Settings → Chat**. Its tokens stay out of the database, so it needs no encryption key. You choose its channels in Marmot.

## Configuration file

List the bots under `chat.connections` in `config.yaml` and restart Marmot:

```yaml
chat:
  connections:
    - provider: slack
      name: Work
      bot_token_env: SLACK_BOT_TOKEN
      app_token_env: SLACK_APP_TOKEN
    - provider: telegram
      name: Home
      bot_token_path: /etc/marmot-chat/telegram-bot
```

Marmot checks the entries when it starts. If one is wrong, Marmot stops with an error that names the entry and the setting. The [configuration reference](index.md#chat) lists every setting.

## Docker

An environment variable can't name an entry of a list, so `MARMOT_CHAT_` variables describe one bot. In Docker Compose, add them to the Marmot service:

```yaml
services:
  marmot:
    environment:
      MARMOT_CHAT_PROVIDER: slack
      MARMOT_CHAT_BOT_TOKEN: ${SLACK_BOT_TOKEN}
      MARMOT_CHAT_APP_TOKEN: ${SLACK_APP_TOKEN}
```

Discord and Telegram take no app token. For more than one bot, use a configuration file. The bot from the environment is connected beside those in the file.

## Helm

The chart passes everything under `config.chat` to Marmot. Keep the tokens in a Kubernetes Secret and mount it as files.

1. Create the Secret:

   ```shell
   kubectl create secret generic marmot-chat \
     --from-literal=slack-bot="${SLACK_BOT_TOKEN}" \
     --from-literal=slack-app="${SLACK_APP_TOKEN}"
   ```

2. Mount it and name the files in your values:

   ```yaml
   config:
     chat:
       connections:
         - provider: slack
           name: Work
           bot_token_path: /etc/marmot-chat/slack-bot
           app_token_path: /etc/marmot-chat/slack-app

   volumes:
     - name: chat-tokens
       secret:
         secretName: marmot-chat

   volumeMounts:
     - name: chat-tokens
       mountPath: /etc/marmot-chat
       readOnly: true
   ```

3. Upgrade the release:

   ```shell
   helm upgrade marmot marmotdata/marmot -f values.yaml
   ```

A token written as `bot_token` in the values ends up in a ConfigMap, which more people can usually read than a Secret. After you change the Secret, restart the pods so Marmot reads the new token.

With several replicas, one of them listens to each bot and another takes over when it stops.

## Turn chat off

To stop Marmot from connecting to any chat service, set `chat.enabled`:

```yaml
chat:
  enabled: false
```

`MARMOT_CHAT_ENABLED=false` does the same.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `set only one of bot_token, bot_token_path and bot_token_env` | Keep one of the three for each token. |
| `the environment variable it names is not set or is empty` | Pass the variable to the server's process or container. |
| `the file could not be read` | Check the mount and that Marmot's user may read the file. |
| `another entry has the same bot` | Remove one of the two entries. |

## Next steps

- [Marmot in Slack, Discord and Telegram](../Chat/index.md): link accounts and choose channels.
- [Configuration reference](index.md#chat)
