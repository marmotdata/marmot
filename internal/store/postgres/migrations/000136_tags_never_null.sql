-- The search text of a glossary term or a team is worked out from its tags too, and Postgres makes the whole of it NULL when there are none. It refuses the row for an empty tag. A list without tags is therefore kept as an empty one and an empty tag is left out, whoever writes them.
CREATE OR REPLACE FUNCTION keep_tags_searchable() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.tags := array_remove(COALESCE(NEW.tags, '{}'), '');
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS glossary_terms_tags ON glossary_terms;
CREATE TRIGGER glossary_terms_tags BEFORE INSERT OR UPDATE OF tags ON glossary_terms
    FOR EACH ROW EXECUTE FUNCTION keep_tags_searchable();
DROP TRIGGER IF EXISTS teams_tags ON teams;
CREATE TRIGGER teams_tags BEFORE INSERT OR UPDATE OF tags ON teams
    FOR EACH ROW EXECUTE FUNCTION keep_tags_searchable();

---- create above / drop below ----

DROP TRIGGER IF EXISTS teams_tags ON teams;
DROP TRIGGER IF EXISTS glossary_terms_tags ON glossary_terms;
DROP FUNCTION IF EXISTS keep_tags_searchable();
