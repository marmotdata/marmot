-- The web addresses that stand in the descriptions, documents, links and metadata of assets, so that Marmot can tell what its assets point at. The server reads the texts beside the saves. A trigger only notes which asset to read, so that whatever writes a text counts, a server of the previous release too.
-- Saves use these tables, in more than one order. So this waits for them for less than the second after which Postgres stops one of two that wait for each other, lets the saves through and tries again. Where they leave no gap it waits longer in the end, so that a server does start.
SET LOCAL lock_timeout = '500ms';
DO $$
BEGIN
    FOR try IN 1..10 LOOP
        BEGIN
            LOCK TABLE assets, documentation, doc_pages IN SHARE ROW EXCLUSIVE MODE;
            RETURN;
        EXCEPTION WHEN lock_not_available THEN
            PERFORM pg_sleep(0.25);
        END;
    END LOOP;
    SET LOCAL lock_timeout = '3s';
    LOCK TABLE assets, documentation, doc_pages IN SHARE ROW EXCLUSIVE MODE;
END
$$;

-- One row for each address an asset names. Only its host is kept in the clear. The parts of the path may be a person's name or a token, so they are kept as hashes with a key of the server, and the user, query and fragment not at all.
CREATE TABLE IF NOT EXISTS asset_web_addresses (
    asset_id VARCHAR(255) NOT NULL,
    -- address is of the host, port and whole path
    address BIGINT NOT NULL,
    -- first and second are of the first two parts of the path, 0 where there is none, and the same on every host
    first BIGINT NOT NULL,
    second BIGINT NOT NULL,
    host TEXT COLLATE "C" NOT NULL,
    -- repeats is how much of its place an earlier row of the asset has: 0 nothing, 1 the host, 2 the first part too and 3 the second as well. So assets are counted at a place without telling them apart.
    repeats SMALLINT NOT NULL,
    PRIMARY KEY (asset_id, address)
);
-- In this order all places are counted in one pass over it
CREATE INDEX IF NOT EXISTS idx_asset_web_addresses_place ON asset_web_addresses (host, first, second, address) INCLUDE (repeats);

-- The assets whose texts are to be read again, by id or MRN. An asset may wait more than once: with a key to say otherwise two saves would wait for each other.
CREATE TABLE IF NOT EXISTS asset_web_addresses_waits (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    asset TEXT NOT NULL
);

CREATE OR REPLACE FUNCTION asset_web_addresses_on_insert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO asset_web_addresses_waits (asset) SELECT id FROM added;
    RETURN NULL;
END
$$;

CREATE OR REPLACE FUNCTION asset_web_addresses_on_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO asset_web_addresses_waits (asset) VALUES (NEW.id);
    RETURN NULL;
END
$$;

-- No foreign key does this, as its plan is kept from when the table was small and would then read all of it for each asset
CREATE OR REPLACE FUNCTION asset_web_addresses_on_delete() RETURNS trigger LANGUAGE plpgsql SET enable_seqscan = off AS $$
BEGIN
    DELETE FROM asset_web_addresses p USING gone WHERE p.asset_id = gone.id;
    RETURN NULL;
END
$$;

CREATE OR REPLACE FUNCTION asset_web_addresses_on_document() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_TABLE_NAME = 'documentation' THEN
        IF TG_OP <> 'INSERT' THEN
            INSERT INTO asset_web_addresses_waits (asset) VALUES (OLD.mrn);
        END IF;
        IF TG_OP = 'INSERT' OR TG_OP = 'UPDATE' AND NEW.mrn <> OLD.mrn THEN
            INSERT INTO asset_web_addresses_waits (asset) VALUES (NEW.mrn);
        END IF;
    ELSE
        IF TG_OP <> 'INSERT' AND OLD.entity_type = 'asset' THEN
            INSERT INTO asset_web_addresses_waits (asset) VALUES (OLD.entity_id);
        END IF;
        IF TG_OP <> 'DELETE' AND NEW.entity_type = 'asset' AND (TG_OP = 'INSERT' OR NEW.entity_id <> OLD.entity_id) THEN
            INSERT INTO asset_web_addresses_waits (asset) VALUES (NEW.entity_id);
        END IF;
    END IF;
    RETURN NULL;
END
$$;

CREATE OR REPLACE TRIGGER asset_web_addresses_insert AFTER INSERT ON assets REFERENCING NEW TABLE AS added FOR EACH STATEMENT EXECUTE FUNCTION asset_web_addresses_on_insert();
CREATE OR REPLACE TRIGGER asset_web_addresses_update AFTER UPDATE ON assets
    FOR EACH ROW WHEN ((OLD.description, OLD.user_description, OLD.external_links, OLD.metadata) IS DISTINCT FROM (NEW.description, NEW.user_description, NEW.external_links, NEW.metadata))
    EXECUTE FUNCTION asset_web_addresses_on_update();
CREATE OR REPLACE TRIGGER asset_web_addresses_delete AFTER DELETE ON assets REFERENCING OLD TABLE AS gone FOR EACH STATEMENT EXECUTE FUNCTION asset_web_addresses_on_delete();
CREATE OR REPLACE TRIGGER asset_web_addresses_document AFTER INSERT OR DELETE ON documentation FOR EACH ROW EXECUTE FUNCTION asset_web_addresses_on_document();
CREATE OR REPLACE TRIGGER asset_web_addresses_document_update AFTER UPDATE ON documentation
    FOR EACH ROW WHEN ((OLD.mrn, OLD.content) IS DISTINCT FROM (NEW.mrn, NEW.content)) EXECUTE FUNCTION asset_web_addresses_on_document();
CREATE OR REPLACE TRIGGER asset_web_addresses_page AFTER INSERT OR DELETE ON doc_pages FOR EACH ROW EXECUTE FUNCTION asset_web_addresses_on_document();
CREATE OR REPLACE TRIGGER asset_web_addresses_page_update AFTER UPDATE ON doc_pages
    FOR EACH ROW WHEN ((OLD.entity_type, OLD.entity_id, OLD.content) IS DISTINCT FROM (NEW.entity_type, NEW.entity_id, NEW.content)) EXECUTE FUNCTION asset_web_addresses_on_document();

---- create above / drop below ----

DROP TRIGGER IF EXISTS asset_web_addresses_page_update ON doc_pages;
DROP TRIGGER IF EXISTS asset_web_addresses_page ON doc_pages;
DROP TRIGGER IF EXISTS asset_web_addresses_document_update ON documentation;
DROP TRIGGER IF EXISTS asset_web_addresses_document ON documentation;
DROP TRIGGER IF EXISTS asset_web_addresses_delete ON assets;
DROP TRIGGER IF EXISTS asset_web_addresses_update ON assets;
DROP TRIGGER IF EXISTS asset_web_addresses_insert ON assets;
DROP FUNCTION IF EXISTS asset_web_addresses_on_document();
DROP FUNCTION IF EXISTS asset_web_addresses_on_delete();
DROP FUNCTION IF EXISTS asset_web_addresses_on_update();
DROP FUNCTION IF EXISTS asset_web_addresses_on_insert();
DROP TABLE IF EXISTS asset_web_addresses_waits;
DROP TABLE IF EXISTS asset_web_addresses;
DELETE FROM instance_settings WHERE key = 'web_addresses.filled';
