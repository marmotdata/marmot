-- These triggers go on tables that every run writes, so a transaction left open makes this give up and be tried again rather than have everybody wait behind it.
SET LOCAL lock_timeout = '3s';

-- The places of the catalog: a data product, a container of a source or the word that names of things begin with. The land itself is the one row without a parent.
CREATE TABLE IF NOT EXISTS land_places (
    id         UUID PRIMARY KEY,
    parent_id  UUID REFERENCES land_places(id) ON DELETE CASCADE,
    rung       TEXT NOT NULL,
    key        TEXT NOT NULL,
    name       TEXT NOT NULL,
    -- person, source or marmot. Only a person's name is a title.
    named_by   TEXT NOT NULL,
    -- live; divided, for a container whose things lie by the words of their names; growing, for a land that is still too small to be kept as it is.
    state      TEXT NOT NULL,
    things     INTEGER NOT NULL DEFAULT 0,
    -- One of the places that are listed by name.
    shown      BOOLEAN NOT NULL DEFAULT FALSE,
    -- How deep in the containers its own places are, and how many things it held when that was decided. Null while it has none.
    split      SMALLINT,
    split_with INTEGER NOT NULL DEFAULT 0,
    -- A container that isn't large is kept whole, rather than told apart by the containers in it.
    folds      BOOLEAN NOT NULL DEFAULT TRUE,
    -- The containers down to this one, when it is one.
    chain      TEXT[],
    -- Of the land alone. The containers that held more than half of everything, so that the containers in them, or the words that names in them begin with, lie beside them and not inside.
    opened     TEXT[],
    worded     TEXT[],
    -- Of the land alone. The sources there are, when the last new one came and when the whole land was laid out, last and first.
    sources    TEXT[],
    came_at    TIMESTAMPTZ,
    laid_at    TIMESTAMPTZ,
    first_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    made_on    DATE NOT NULL DEFAULT CURRENT_DATE,
    changed_on DATE NOT NULL DEFAULT CURRENT_DATE
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_land_places_key ON land_places (parent_id, rung, key);
CREATE UNIQUE INDEX IF NOT EXISTS idx_land_places_land ON land_places (rung) WHERE parent_id IS NULL;

-- Where each thing lies. There is no foreign key to assets, as checking it would hold every asset while the land is first worked out.
CREATE TABLE IF NOT EXISTS land_members (
    asset_id         VARCHAR(255) PRIMARY KEY,
    place_id         UUID,
    inner_id         UUID,
    -- Why it lies there: product, container, installs, word, names, or holds for a container, which is around things and in no place.
    rule             TEXT NOT NULL DEFAULT '',
    inner_rule       TEXT NOT NULL DEFAULT '',
    -- The thing that it named when it was put there, when that is why.
    through_id       VARCHAR(255),
    inner_through_id VARCHAR(255),
    -- What the place was worked out from: its innermost container, the first word of its name and its data products. It is placed again only when one of them changes.
    lies             TEXT NOT NULL DEFAULT '',
    word             TEXT NOT NULL DEFAULT '',
    products         TEXT[],
    -- The places it would be in once more things like it come.
    waits            TEXT[]
);
CREATE INDEX IF NOT EXISTS idx_land_members_place ON land_members (place_id, asset_id);
CREATE INDEX IF NOT EXISTS idx_land_members_inner ON land_members (inner_id, asset_id) WHERE inner_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_land_members_waits ON land_members USING gin (waits) WHERE waits IS NOT NULL;

-- What has changed since the land was last worked out, listed with the change itself. Each is a row of its own, so that listing one never waits for another transaction, and the reader drops the repeats. An end of a link is listed by its MRN, which is all the link has, and only of the links that say where something lies.
CREATE TABLE IF NOT EXISTS land_changed (
    id       BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    asset_id TEXT,
    mrn      TEXT
);

CREATE OR REPLACE FUNCTION land_changed_assets() RETURNS TRIGGER AS $$
BEGIN
    INSERT INTO land_changed (asset_id) SELECT id FROM changed;
    RETURN NULL;
END
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION land_changed_asset() RETURNS TRIGGER AS $$
BEGIN
    INSERT INTO land_changed (asset_id) VALUES (NEW.id);
    RETURN NULL;
END
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION land_changed_products() RETURNS TRIGGER AS $$
BEGIN
    INSERT INTO land_changed (asset_id) SELECT DISTINCT asset_id FROM changed;
    RETURN NULL;
END
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION land_changed_links() RETURNS TRIGGER AS $$
BEGIN
    INSERT INTO land_changed (mrn) SELECT source_mrn FROM changed WHERE type IN ('CONTAINS', 'DEPLOYS') AND origin <> 'observed' UNION SELECT target_mrn FROM changed WHERE type IN ('CONTAINS', 'DEPLOYS') AND origin <> 'observed';
    RETURN NULL;
END
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION land_changed_link() RETURNS TRIGGER AS $$
BEGIN
    INSERT INTO land_changed (mrn) VALUES (OLD.source_mrn), (OLD.target_mrn), (NEW.source_mrn), (NEW.target_mrn);
    RETURN NULL;
END
$$ LANGUAGE plpgsql;

CREATE OR REPLACE TRIGGER land_changed_insert AFTER INSERT ON assets REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION land_changed_assets();
CREATE OR REPLACE TRIGGER land_changed_delete AFTER DELETE ON assets REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION land_changed_assets();
-- Row by row, as its condition costs next to nothing where nothing changed: a pipeline that finds nothing new only moves an asset's updated_at.
CREATE OR REPLACE TRIGGER land_changed_update AFTER UPDATE ON assets FOR EACH ROW
    WHEN ((OLD.name, OLD.mrn, OLD.type, OLD.is_stub) IS DISTINCT FROM (NEW.name, NEW.mrn, NEW.type, NEW.is_stub)) EXECUTE FUNCTION land_changed_asset();
CREATE OR REPLACE TRIGGER land_changed_insert AFTER INSERT ON data_product_memberships REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION land_changed_products();
CREATE OR REPLACE TRIGGER land_changed_delete AFTER DELETE ON data_product_memberships REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION land_changed_products();
CREATE OR REPLACE TRIGGER land_changed_insert AFTER INSERT ON lineage_edges REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION land_changed_links();
CREATE OR REPLACE TRIGGER land_changed_delete AFTER DELETE ON lineage_edges REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION land_changed_links();
CREATE OR REPLACE TRIGGER land_changed_update AFTER UPDATE ON lineage_edges FOR EACH ROW
    WHEN ((OLD.source_mrn, OLD.target_mrn, OLD.type) IS DISTINCT FROM (NEW.source_mrn, NEW.target_mrn, NEW.type) AND (OLD.type IN ('CONTAINS', 'DEPLOYS') OR NEW.type IN ('CONTAINS', 'DEPLOYS'))) EXECUTE FUNCTION land_changed_link();

---- create above / drop below ----

DROP TRIGGER IF EXISTS land_changed_update ON lineage_edges;
DROP TRIGGER IF EXISTS land_changed_delete ON lineage_edges;
DROP TRIGGER IF EXISTS land_changed_insert ON lineage_edges;
DROP TRIGGER IF EXISTS land_changed_delete ON data_product_memberships;
DROP TRIGGER IF EXISTS land_changed_insert ON data_product_memberships;
DROP TRIGGER IF EXISTS land_changed_update ON assets;
DROP TRIGGER IF EXISTS land_changed_delete ON assets;
DROP TRIGGER IF EXISTS land_changed_insert ON assets;
DROP FUNCTION IF EXISTS land_changed_link();
DROP FUNCTION IF EXISTS land_changed_links();
DROP FUNCTION IF EXISTS land_changed_products();
DROP FUNCTION IF EXISTS land_changed_asset();
DROP FUNCTION IF EXISTS land_changed_assets();
DROP TABLE IF EXISTS land_changed;
DROP TABLE IF EXISTS land_members;
DROP TABLE IF EXISTS land_places;
