-- A fact Marmot suggests is a knowledge entry nobody has confirmed. origin says where it came from and is written once. confirm_by is the last day to confirm it: it is emptied when a person does, so an entry that has one was never confirmed, also once it is retired. review_reason says why an entry has to be looked at now, and is empty when nothing does.
ALTER TABLE knowledge_entries
    ADD COLUMN IF NOT EXISTS origin        JSONB,
    ADD COLUMN IF NOT EXISTS confirm_by    DATE,
    ADD COLUMN IF NOT EXISTS review_reason TEXT NOT NULL DEFAULT '';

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

-- The asset of an entry nobody confirmed stays a stub, which search, lists and counts leave out, whoever writes to it.
CREATE OR REPLACE FUNCTION knowledge_unconfirmed_stays_stub() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.is_stub := EXISTS (SELECT 1 FROM knowledge_entries WHERE asset_id = NEW.id AND confirm_by IS NOT NULL);
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS knowledge_unconfirmed_stays_stub ON assets;
CREATE TRIGGER knowledge_unconfirmed_stays_stub BEFORE UPDATE ON assets
    FOR EACH ROW WHEN (OLD.is_stub AND NOT NEW.is_stub)
    EXECUTE FUNCTION knowledge_unconfirmed_stays_stub();

-- Removing an asset takes the links to it along, so the facts about it are told before they lose sight of it.
CREATE OR REPLACE FUNCTION knowledge_target_removed() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE knowledge_entries k
    SET review_reason = COALESCE(OLD.name, OLD.mrn, 'An asset') || ' was removed on ' || to_char(NOW(), 'FMDD FMMonth YYYY') || '.'
    WHERE k.kind = 'fact' AND k.state_rank IN (0, 4) AND k.review_reason = ''
      AND k.asset_id IN (SELECT entry_id FROM knowledge_links WHERE target_id = OLD.id);
    RETURN OLD;
END;
$$;

DROP TRIGGER IF EXISTS knowledge_target_removed ON assets;
CREATE TRIGGER knowledge_target_removed BEFORE DELETE ON assets
    FOR EACH ROW EXECUTE FUNCTION knowledge_target_removed();

---- create above / drop below ----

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
ALTER TABLE knowledge_links DROP COLUMN IF EXISTS seen, DROP COLUMN IF EXISTS field_path;
ALTER TABLE knowledge_entries DROP COLUMN IF EXISTS review_reason, DROP COLUMN IF EXISTS confirm_by, DROP COLUMN IF EXISTS origin;
