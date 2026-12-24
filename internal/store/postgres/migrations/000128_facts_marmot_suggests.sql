-- A fact Marmot suggests is a knowledge entry nobody has confirmed. origin says where it came from and is written once. confirm_by is the last day to confirm it: it is emptied when a person does, so an entry that has one was never confirmed, also once it is retired. review_reason says why an entry has to be looked at now, and is empty when nothing does. passed_on is set once the person a suggestion came from has kept it and it waits for someone who may edit: until then only they see it. words_key is the same for the same words of one person about the same things.
ALTER TABLE knowledge_entries
    ADD COLUMN IF NOT EXISTS origin        JSONB,
    ADD COLUMN IF NOT EXISTS confirm_by    DATE,
    ADD COLUMN IF NOT EXISTS review_reason TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS passed_on     BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS words_key     TEXT;

-- by_person says that someone signed in as themselves made the change, and not a key or an app that acts for them. says stands for the name and the text the entry had then.
ALTER TABLE knowledge_status_events
    ADD COLUMN IF NOT EXISTS by_person BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS says      TEXT    NOT NULL DEFAULT '';

-- field_path is the one column of its target a link is about, empty for the whole of it. seen is what the entry rested on when it was last saved or looked at: the target's name, and the columns the entry names with their types.
ALTER TABLE knowledge_links
    ADD COLUMN IF NOT EXISTS field_path TEXT  NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS seen       JSONB NOT NULL DEFAULT '{}';

CREATE TABLE IF NOT EXISTS knowledge_checks (
    id              UUID         PRIMARY KEY DEFAULT gen_random_uuid(),
    entry_id        VARCHAR(255) NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
    statement       TEXT         NOT NULL,
    condition       TEXT         NOT NULL CHECK (condition IN ('matches_some', 'matches_none', 'field_equals')),
    selector_type   TEXT         NOT NULL CHECK (selector_type IN ('tag', 'type', 'provider', 'asset')),
    selector_value  TEXT         NOT NULL,
    -- asset_id is the asset of a check on one. A merge moves it to the asset that stays, as it does everything that refers to one.
    asset_id        VARCHAR(255) REFERENCES assets(id) ON DELETE SET NULL,
    field           TEXT         NOT NULL DEFAULT '',
    value           TEXT         NOT NULL DEFAULT '',
    state           TEXT         NOT NULL DEFAULT 'unknown' CHECK (state IN ('unknown', 'true', 'false')),
    -- found is what the last look found: the name of an asset that matches, or the field's value.
    found           TEXT         NOT NULL DEFAULT '',
    since           TIMESTAMPTZ,
    last_checked_at TIMESTAMPTZ,
    created_by      TEXT         NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS knowledge_checks_entry_idx ON knowledge_checks (entry_id);
CREATE INDEX IF NOT EXISTS knowledge_checks_asset_idx ON knowledge_checks (asset_id) WHERE asset_id IS NOT NULL;

-- An entry nobody confirmed ranks after every state, so no reader that asks for states finds it, the previous release's included: 4 while it waits, 5 once it is retired.
CREATE OR REPLACE FUNCTION knowledge_entries_derive() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.state_rank := knowledge_state_rank(NEW.status);
    IF NEW.confirm_by IS NOT NULL THEN
        NEW.state_rank := CASE WHEN NEW.state_rank = 1 THEN 4 ELSE 5 END;
    END IF;
    BEGIN
        NEW.search_text := knowledge_search_text(NEW.asset_id, NEW.fields);
    EXCEPTION WHEN program_limit_exceeded THEN
        NEW.search_text := COALESCE(NEW.search_text, (SELECT setweight(to_tsvector('simple', COALESCE(name, '')), 'A') FROM assets WHERE id = NEW.asset_id));
    END;
    RETURN NEW;
END;
$$;

-- Two servers that hear the same words at once note them once.
CREATE UNIQUE INDEX IF NOT EXISTS knowledge_entries_words_idx ON knowledge_entries (words_key) WHERE state_rank = 4;

-- The asset of an entry nobody confirmed stays a stub, which search, lists and counts leave out, whoever writes to it. Once it is confirmed it is none again: an edit that read it before and is written after changes nothing.
CREATE OR REPLACE FUNCTION knowledge_unconfirmed_stays_stub() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.is_stub THEN
        IF EXISTS (SELECT 1 FROM knowledge_entries WHERE asset_id = NEW.id AND origin IS NOT NULL AND confirm_by IS NULL) THEN
            RETURN OLD;
        END IF;
        RETURN NEW;
    END IF;
    NEW.is_stub := EXISTS (SELECT 1 FROM knowledge_entries WHERE asset_id = NEW.id AND confirm_by IS NOT NULL);
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS knowledge_unconfirmed_stays_stub ON assets;
CREATE TRIGGER knowledge_unconfirmed_stays_stub BEFORE UPDATE ON assets
    FOR EACH ROW WHEN (OLD.is_stub <> NEW.is_stub)
    EXECUTE FUNCTION knowledge_unconfirmed_stays_stub();

-- Removing an asset takes the links to it along, so the facts about it are told before they lose sight of it. The history of a fact nobody confirmed goes with the fact, since its notes are between two people.
CREATE OR REPLACE FUNCTION knowledge_target_removed() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE knowledge_entries k
    SET review_reason = COALESCE(OLD.name, OLD.mrn, 'An asset') || ' was removed on ' || to_char(NOW(), 'FMDD FMMonth YYYY') || '.'
    WHERE k.kind = 'fact' AND k.state_rank IN (0, 4) AND k.review_reason = ''
      AND k.asset_id IN (SELECT entry_id FROM knowledge_links WHERE target_id = OLD.id);
    IF EXISTS (SELECT 1 FROM knowledge_entries WHERE asset_id = OLD.id AND confirm_by IS NOT NULL) THEN
        PERFORM set_config('marmot.removing_unconfirmed', 'on', true);
        DELETE FROM knowledge_status_events WHERE asset_id = OLD.id;
        PERFORM set_config('marmot.removing_unconfirmed', '', true);
    END IF;
    RETURN OLD;
END;
$$;

DROP TRIGGER IF EXISTS knowledge_target_removed ON assets;
CREATE TRIGGER knowledge_target_removed BEFORE DELETE ON assets
    FOR EACH ROW EXECUTE FUNCTION knowledge_target_removed();

-- The history is kept as it was written, but for a fact nobody confirmed, whose history goes with it.
CREATE OR REPLACE FUNCTION knowledge_status_events_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND current_setting('marmot.removing_unconfirmed', true) = 'on' THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'knowledge_status_events is append-only';
END;
$$;

-- What a person said goes with their account: what was never confirmed as a whole with its notes, and of the rest their own words and the conversation.
CREATE OR REPLACE FUNCTION knowledge_words_go_with_account() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM assets WHERE id IN (SELECT asset_id FROM knowledge_entries WHERE confirm_by IS NOT NULL AND origin->>'said_by' = OLD.id::text);
    UPDATE knowledge_entries SET origin = origin - 'evidence' - 'conversation_id' - 'turn_id' WHERE origin->>'said_by' = OLD.id::text;
    RETURN OLD;
END;
$$;

DROP TRIGGER IF EXISTS knowledge_words_go_with_account ON users;
CREATE TRIGGER knowledge_words_go_with_account BEFORE DELETE ON users
    FOR EACH ROW EXECUTE FUNCTION knowledge_words_go_with_account();

---- create above / drop below ----

DROP TRIGGER IF EXISTS knowledge_words_go_with_account ON users;
DROP FUNCTION IF EXISTS knowledge_words_go_with_account();
CREATE OR REPLACE FUNCTION knowledge_status_events_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'knowledge_status_events is append-only';
END;
$$;

DROP TRIGGER IF EXISTS knowledge_target_removed ON assets;
DROP FUNCTION IF EXISTS knowledge_target_removed();
DROP TRIGGER IF EXISTS knowledge_unconfirmed_stays_stub ON assets;
DROP FUNCTION IF EXISTS knowledge_unconfirmed_stays_stub();

-- What nobody confirmed must not turn into an ordinary draft.
DELETE FROM assets WHERE type = 'Fact' AND id IN (SELECT asset_id FROM knowledge_entries WHERE confirm_by IS NOT NULL);

CREATE OR REPLACE FUNCTION knowledge_entries_derive() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.state_rank := knowledge_state_rank(NEW.status);
    BEGIN
        NEW.search_text := knowledge_search_text(NEW.asset_id, NEW.fields);
    EXCEPTION WHEN program_limit_exceeded THEN
        NEW.search_text := COALESCE(NEW.search_text, (SELECT setweight(to_tsvector('simple', COALESCE(name, '')), 'A') FROM assets WHERE id = NEW.asset_id));
    END;
    RETURN NEW;
END;
$$;

DROP TABLE IF EXISTS knowledge_checks;
DROP INDEX IF EXISTS knowledge_entries_words_idx;
ALTER TABLE knowledge_status_events DROP COLUMN IF EXISTS says, DROP COLUMN IF EXISTS by_person;
ALTER TABLE knowledge_links DROP COLUMN IF EXISTS seen, DROP COLUMN IF EXISTS field_path;
ALTER TABLE knowledge_entries DROP COLUMN IF EXISTS words_key, DROP COLUMN IF EXISTS passed_on, DROP COLUMN IF EXISTS review_reason, DROP COLUMN IF EXISTS confirm_by, DROP COLUMN IF EXISTS origin;
