-- Who describes each glossary term: a pipeline run's writer key, or "ui" for a person, so a run that stops sending a term withdraws only itself and the term goes when nobody describes it, as asset contributions do.
CREATE TABLE IF NOT EXISTS glossary_term_writers (
    term_id    UUID NOT NULL REFERENCES glossary_terms(id) ON DELETE CASCADE,
    writer     TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (term_id, writer)
);

CREATE INDEX IF NOT EXISTS idx_glossary_term_writers_writer ON glossary_term_writers (writer);

---- create above / drop below ----

DROP INDEX IF EXISTS idx_glossary_term_writers_writer;
DROP TABLE IF EXISTS glossary_term_writers;
