-- An agent that starts on text written outside Marmot, such as a request to a webhook, posts what it made of it to a chat channel only when the person who saved it was told so and saved it all the same. This is the channel they were told of: its connection and its id there, since a team can point its setting at another one. Empty is none.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS posts_received_to TEXT NOT NULL DEFAULT '';

---- create above / drop below ----

ALTER TABLE tasks DROP COLUMN IF EXISTS posts_received_to;
