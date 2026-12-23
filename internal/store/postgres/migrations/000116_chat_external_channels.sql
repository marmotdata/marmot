-- A channel can be shared with another company, whose people then read what Marmot says there. external is whether the platform last said so, and external_confirmed that whoever manages the team knows and allows it.
ALTER TABLE chat_destinations ADD COLUMN IF NOT EXISTS external BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE chat_destinations ADD COLUMN IF NOT EXISTS external_confirmed BOOLEAN NOT NULL DEFAULT FALSE;

---- create above / drop below ----

ALTER TABLE chat_destinations DROP COLUMN IF EXISTS external_confirmed;
ALTER TABLE chat_destinations DROP COLUMN IF EXISTS external;
