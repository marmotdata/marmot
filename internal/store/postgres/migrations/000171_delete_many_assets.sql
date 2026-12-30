-- Postgres doesn't know how many rows a statement deleted, so it compared each deleted asset with each row of search_index, which took more than a minute for 20,000 of them. A list it knows it looks up by its index or a hash, and a connection may not keep the plan it made for a short one.
CREATE OR REPLACE FUNCTION sync_asset_search_on_delete()
 RETURNS trigger
 LANGUAGE plpgsql
 SET plan_cache_mode = force_custom_plan
AS $function$
DECLARE
    gone TEXT[];
BEGIN
    INSERT INTO summary_counts (dimension, key, count)
    SELECT dimension, key, SUM(n)
    FROM (
        SELECT 'entity_type' AS dimension, 'asset' AS key, -1 AS n FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'type', type, -1 FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'provider', unnest(providers), -1 FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'tag', unnest(tags), -1 FROM deleted WHERE is_stub = FALSE
    ) changes
    WHERE key IS NOT NULL
    GROUP BY dimension, key
    ORDER BY dimension, key
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    SELECT array_agg(id) INTO gone FROM deleted;
    DELETE FROM search_index WHERE type = 'asset' AND entity_id = ANY (gone);
    DELETE FROM asset_tags WHERE asset_id = ANY (gone);

    RETURN NULL;
END;
$function$;

-- It read every word there is for each word of a deleted name when the table was last looked at while it was small
ALTER FUNCTION search_name_words_on_delete() SET enable_seqscan = off;

---- create above / drop below ----

ALTER FUNCTION search_name_words_on_delete() RESET enable_seqscan;

CREATE OR REPLACE FUNCTION sync_asset_search_on_delete()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
BEGIN
    INSERT INTO summary_counts (dimension, key, count)
    SELECT dimension, key, SUM(n)
    FROM (
        SELECT 'entity_type' AS dimension, 'asset' AS key, -1 AS n FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'type', type, -1 FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'provider', unnest(providers), -1 FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'tag', unnest(tags), -1 FROM deleted WHERE is_stub = FALSE
    ) changes
    WHERE key IS NOT NULL
    GROUP BY dimension, key
    ORDER BY dimension, key
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    DELETE FROM search_index WHERE type = 'asset' AND entity_id IN (SELECT id FROM deleted);
    DELETE FROM asset_tags WHERE asset_id IN (SELECT id FROM deleted);

    RETURN NULL;
END;
$function$;
