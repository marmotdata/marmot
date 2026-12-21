# Rocket.Chat fixture

A real Rocket.Chat 9.1 (`rocketchat/rocket.chat`, pinned by digest) on a single-node MongoDB 8.0 replica set (`mongo`), tier A. Together they run in about 800 MB: Rocket.Chat about 515 MB and MongoDB about 275 MB with its cache capped at 256 MB.

MongoDB's health check starts the replica set Rocket.Chat needs. Rocket.Chat creates Ada as its admin from the environment, with the setup wizard marked done and email two-factor sign-in off. The test then seeds everything else through the REST API as Ada: the `marmot.bot` user with the `bot` and `user` roles, its personal access token (created as the bot, confirmed with its password), the public team `data` and the private team `board`, and the rooms.

What the bot belongs to: the two teams' main rooms, sales, pipelines (read-only, in `data`), board-news (in `board`), leadership (private group), old-launch (archived), doomed, and the sales-chat discussion. It is not in general, lobby (public) or secrets (private), which must not appear. A direct message between Ada and the bot holds a trap text, and the users' email addresses are traps too: none may reach the catalog. Rocket.Chat picks every ID, so the test reads them from the API and passes them to `expected.json` as variables.

- Tools: `send_message` and `post_report` post to sales through `fixture/toolcall` (copied from the mattermost fixture), the posts are read back through the API as Ada, and each is deleted through the undo it returned. Posts to channels outside `tools.channels`, archived, or that the bot is not in, are refused, and a direct message the bot wrote is never deleted, even with a receipt made from its token.
- Trigger: a `message_posted` watch on sales fires on Ada's message that contains the keyword and not on the bot's own.
- Removal: Ada deletes doomed with `channels.delete`.
- Break: Ada archives sales before the first run.
