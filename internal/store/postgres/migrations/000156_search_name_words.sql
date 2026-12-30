-- A search for a word that many names hold ranked each of those names. Of the names with a word the shortest are the most like it, so their words are kept with how long the name is, and an index gives the best first. Triggers keep them, so a server of the previous release does too.
CREATE TABLE IF NOT EXISTS search_name_words (
    -- A word of the name as pg_trgm splits it: letters and digits in lower case
    word    TEXT COLLATE "C" NOT NULL,
    -- How many different trigrams the whole name has. Of two names with a word the one with fewer is more like it, which is the order similarity() gives
    trgms   SMALLINT NOT NULL,
    of_type TEXT NOT NULL,
    of_id   TEXT NOT NULL,
    PRIMARY KEY (word, trgms, of_type, of_id)
);

-- A word is cut at 500 letters, as an index holds no more than 2,700 bytes of a row and saving an asset must not fail for its name.
CREATE OR REPLACE FUNCTION search_name_words_of(name TEXT) RETURNS SETOF TEXT
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT DISTINCT left(w, 500) FROM regexp_split_to_table(lower(name), '[^[:alnum:]]+') w WHERE w <> ''
$$;

CREATE OR REPLACE FUNCTION search_name_trgms(name TEXT) RETURNS SMALLINT
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT least(cardinality(show_trgm(name)), 32767)::smallint
$$;

CREATE OR REPLACE FUNCTION search_name_words_on_insert() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO search_name_words (word, trgms, of_type, of_id)
    SELECT w, search_name_trgms(n.name), n.type, n.entity_id FROM added n, search_name_words_of(n.name) w
    ON CONFLICT DO NOTHING;
    RETURN NULL;
END
$$;

-- Postgres would read every word there is when many assets go at once, and a connection keeps to that plan when a single one goes after it
CREATE OR REPLACE FUNCTION search_name_words_on_delete() RETURNS trigger
LANGUAGE plpgsql SET enable_hashjoin = off SET enable_mergejoin = off AS $$
BEGIN
    -- OFFSET 0 has the words worked out first, so that each is looked up by the whole key
    DELETE FROM search_name_words s
    USING (SELECT w, search_name_trgms(o.name) AS n, o.type, o.entity_id FROM removed o, search_name_words_of(o.name) w OFFSET 0) gone
    WHERE s.word = gone.w AND s.trgms = gone.n AND s.of_type = gone.type AND s.of_id = gone.entity_id;
    RETURN NULL;
END
$$;

CREATE OR REPLACE FUNCTION search_name_words_on_rename() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM search_name_words s USING search_name_words_of(OLD.name) w
    WHERE s.word = w AND s.trgms = search_name_trgms(OLD.name) AND s.of_type = OLD.type AND s.of_id = OLD.entity_id;
    INSERT INTO search_name_words (word, trgms, of_type, of_id)
    SELECT w, search_name_trgms(NEW.name), NEW.type, NEW.entity_id FROM search_name_words_of(NEW.name) w
    ON CONFLICT DO NOTHING;
    RETURN NULL;
END
$$;

CREATE OR REPLACE TRIGGER search_name_words_insert AFTER INSERT ON search_index
    REFERENCING NEW TABLE AS added FOR EACH STATEMENT EXECUTE FUNCTION search_name_words_on_insert();
CREATE OR REPLACE TRIGGER search_name_words_delete AFTER DELETE ON search_index
    REFERENCING OLD TABLE AS removed FOR EACH STATEMENT EXECUTE FUNCTION search_name_words_on_delete();
-- For each row, as an update that keeps the name then costs nothing
CREATE OR REPLACE TRIGGER search_name_words_update AFTER UPDATE OF name ON search_index
    FOR EACH ROW WHEN (OLD.name IS DISTINCT FROM NEW.name) EXECUTE FUNCTION search_name_words_on_rename();

---- create above / drop below ----

DROP TRIGGER IF EXISTS search_name_words_update ON search_index;
DROP TRIGGER IF EXISTS search_name_words_delete ON search_index;
DROP TRIGGER IF EXISTS search_name_words_insert ON search_index;
DROP FUNCTION IF EXISTS search_name_words_on_rename();
DROP FUNCTION IF EXISTS search_name_words_on_delete();
DROP FUNCTION IF EXISTS search_name_words_on_insert();
DROP FUNCTION IF EXISTS search_name_trgms(TEXT);
DROP FUNCTION IF EXISTS search_name_words_of(TEXT);
DROP TABLE IF EXISTS search_name_words;
