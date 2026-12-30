---
title: Add a chat platform
description: Implement the Platform interface so people can ask Marmot from another chat service, test it against a fake server and register it.
---

import { Steps, Step } from '@site/src/components/Steps';

# Add a chat platform

Add a chat service to Marmot by writing one Go package that implements `chat.Platform`. The package listens, sends and edits messages. Marmot does the rest, which includes linking accounts, choosing what a channel may see, asking the model and approving changes. A platform connects out from Marmot, so choose a service that offers a WebSocket or polling.

[Marmot in Slack, Discord and Telegram](../Chat/index.md) describes what people see.

## Before you start

- You can build and test Marmot. See [local development](local-development.md).
- The service has bot accounts, and tells a bot who wrote each message by an id that person can't choose.
- A bot can send direct messages and edit what it posted.

## Write the platform

<Steps>
<Step title="Add the package">

Create `internal/integrations/<platform>` with a `Client` that implements `chat.Platform` from `internal/integrations/chat`. The packages `slack`, `discord` and `telegram` beside it are complete examples.

| Method | What it does |
| --- | --- |
| `Provider` | Returns the platform's id, such as `slack`. Add it to the constants in `chat` |
| `Limits` | Says how long a message, card and button may be, and how often a message may be edited |
| `Verify` | Asks who the bot is and lists in plain words what stops it from working |
| `ListenKey` | Returns the same key for connections that share one listener. Use `chat.TokenKey` |
| `Listen` | Holds the connection until its context ends, and passes on what people send |
| `Send`, `Edit`, `Delete` | Work on the bot's own messages |
| `Channels` | Lists where the bot can post, or returns `chat.ErrNoChannelList` |
| `DirectChannel` | Returns the channel for one person's direct messages |

</Step>
<Step title="Hand over what people send">

Call the `chat.Handler` that `Listen` receives:

- `Message` takes direct messages, mentions and replies to the bot. Drop everything else.
- `Command` takes `link`, `unlink`, `new` and `help`.
- `Press` takes buttons. Read the id with `chat.ButtonID`.

Fill in `Actor` from what the service authenticated, never from the text. Put text by anyone other than the sender in `Quoted`. Give each event the same `EventID` when the service delivers it again.

When `Message` returns an error, leave the message unacknowledged so that the service delivers it again.

</Step>
<Step title="Render messages">

Text arrives in the markup that `chat.Parse` reads. Turn its blocks and spans into the service's own format and escape every value. Cards may hold data from a source, so nothing in one may become a link, a mention or a command.

Call `chat.Fit` before each send and edit. It returns an error for a message over a limit in `Limits`, so nothing is cut without the caller knowing. `chat.Plain` turns a card into text for a service without cards.

</Step>
<Step title="Report errors the way callers expect">

| When | Return |
| --- | --- |
| The service refuses the token | An error that matches `chat.ErrFatal` |
| The service asks you to wait | `*chat.RateLimitedError`. Don't wait in `Send` or `Edit` |
| The message or channel is gone | An error that matches `chat.ErrGone` |
| An edit changes nothing | `nil` |

`chat.HTTPClient` and `chat.Do` handle redirects and `Retry-After`. Never put a token in an error or a log line.

</Step>
<Step title="Register it">

1. Add the client to `ChatPlatforms` in `internal/api/v1/chat_wiring.go`. The API and the configuration then accept it.
2. Add its steps and token fields to `web/marmot/src/lib/chat/platforms.ts`, with their text in `messages/en.json`.
3. Add a page for it beside the ones for [Slack](../Chat/slack.md), [Discord](../Chat/discord.md) and [Telegram](../Chat/telegram.md).

</Step>
</Steps>

## Test it

`internal/integrations/chat/chattest` lets you test a platform without a network or an account:

| Type | What it stands in for |
| --- | --- |
| `API` | The service's web API. `Handle` answers a path and `Next` queues an answer, such as `chattest.TooMany` |
| `Dialer` and `Conn` | A WebSocket on which the test plays the service |
| `Handler` | Marmot. It records messages, commands and presses |
| `Cursor` | Where a poll got to |

Point the client at the fake API and check what it sends:

```go
func TestSend(t *testing.T) {
	api := chattest.NewAPI(t)
	api.Handle("/messages", func(chattest.Request) chattest.Reply {
		return chattest.Reply{Body: map[string]any{"id": "m1"}}
	})
	c := New()
	c.API = api.URL

	_, err := c.Send(t.Context(), &chat.Credentials{BotToken: "token"},
		chat.Target{ChannelID: "general"}, chat.Outgoing{Text: "Hello"})
	require.NoError(t, err)
	require.Len(t, api.Requests("/messages"), 1)
}
```

Cover each of these:

- A direct message, a mention, a reply to the bot and a message that isn't for it.
- The same event delivered twice, with one `EventID`.
- A dropped connection that reconnects, and a refused token that doesn't.
- A rate limit on a send and on an edit.
- Every kind of card at its largest, and one that is over a limit.
- Values that hold markup, links and mentions, which arrive as plain text.
- Errors and logs without the token.

## Next steps

- [Marmot in Slack, Discord and Telegram](../Chat/index.md)
- [Translations](translations.md) for the text you add to the console
