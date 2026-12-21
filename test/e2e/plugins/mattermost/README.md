# Mattermost fixture

A real Mattermost Team Edition 12.2 (`mattermost/mattermost-team-edition`, pinned by digest) on Postgres, tier A. It runs in about 250 MB.

The image has no shell, so the test bootstraps it with `mmctl --local` over the container's local-mode socket, one command per line of `fixture/seed.mmctl`: Ada as system admin, the `marmot` account, the Acme Corp team, and the channels. It then generates access tokens for both accounts and converts `marmot` to a bot. Channels `mmctl --local` creates have no creator, so the test also creates Analytics through the API as Ada, which gives one channel a creator.

What the bot belongs to: Town Square and Off-Topic (joined with the team), Sales, Leadership (private), Old launch (archived), Doomed and Analytics. It is not in Secrets (private) or Lobby (public), which must not appear. Mattermost picks every ID, so the test reads them through the API and passes them to `expected.json` as variables.

- Tools: `send_message` and `post_report` post to Sales through `fixture/toolcall` (copied from the airflow fixture), the posts are read back through the API as Ada, and each is deleted through the undo it returned. Posts to channels outside `tools.channels`, archived, or that the bot is not in, are refused.
- Trigger: a `message_posted` watch on Sales fires on Ada's post that contains the keyword and not on the bot's own.
- Removal: `mmctl channel delete acme:doomed --confirm` deletes Doomed for good.
- Break: Sales is archived before the first run.
