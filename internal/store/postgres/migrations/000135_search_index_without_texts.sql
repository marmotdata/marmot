---- tern: disable-tx ----

-- The index for names that start with a word also held the description, and an index entry has room for about 2,700 bytes: whatever had a long, varied description could not be saved. No search is faster for the columns it carried: every one that uses it reads the row itself, for a column it does not have. The new one is there before the old one goes.

-- One that an interrupted run left unfinished
DROP INDEX CONCURRENTLY IF EXISTS idx_search_index_name_start;
CREATE INDEX CONCURRENTLY idx_search_index_name_start ON search_index (type, lower(name) text_pattern_ops);
DROP INDEX CONCURRENTLY IF EXISTS idx_search_index_name_prefix;

---- create above / drop below ----

-- As it was, or without the description when one that is stored by now is too long for it
DO $$
BEGIN
    CREATE INDEX IF NOT EXISTS idx_search_index_name_prefix ON search_index (type, lower(name) text_pattern_ops)
        INCLUDE (entity_id, description, url_path, updated_at, asset_type, primary_provider);
EXCEPTION WHEN program_limit_exceeded THEN
    CREATE INDEX IF NOT EXISTS idx_search_index_name_prefix ON search_index (type, lower(name) text_pattern_ops)
        INCLUDE (entity_id, url_path, updated_at, asset_type, primary_provider);
END
$$;
DROP INDEX IF EXISTS idx_search_index_name_start;
