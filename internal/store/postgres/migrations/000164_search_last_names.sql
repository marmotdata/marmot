---- tern: disable-tx ----

-- A question names shop.public.orders or acme/orders by the last part alone, and looks at every asset with that name before it says which is meant. The names of a million assets can't be read through for that.

-- One that an interrupted run left unfinished
DROP INDEX CONCURRENTLY IF EXISTS idx_search_index_last_name;
CREATE INDEX CONCURRENTLY idx_search_index_last_name ON search_index (type, lower(regexp_replace(name, '^.*[/.]', '')));

---- create above / drop below ----

DROP INDEX IF EXISTS idx_search_index_last_name;
