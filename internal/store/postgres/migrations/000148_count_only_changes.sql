-- Every update of an asset took the total of all assets down by one and up again, so updates of different assets waited for each other.
CREATE OR REPLACE FUNCTION sync_asset_search_on_update()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
BEGIN
    DELETE FROM asset_tags WHERE asset_id IN (SELECT id FROM deleted);

    -- Insert new data
    INSERT INTO search_index (
        type, entity_id, name, description, search_text, updated_at,
        asset_type, primary_provider, providers, tags, url_path, mrn,
        created_by, created_at, metadata
    )
    SELECT
        'asset', id, name, COALESCE(user_description, description),
        search_text, updated_at,
        type, providers[1], providers, tags,
        '/discover/' || COALESCE(SUBSTRING(mrn FROM '^mrn://asset/(.+)$'), LOWER(type) || '/unknown/' || id),
        mrn,
        created_by, created_at, metadata
    FROM inserted
    WHERE is_stub = FALSE
    ON CONFLICT (type, entity_id) DO UPDATE SET
        name = EXCLUDED.name, description = EXCLUDED.description,
        search_text = EXCLUDED.search_text, updated_at = EXCLUDED.updated_at,
        asset_type = EXCLUDED.asset_type, primary_provider = EXCLUDED.primary_provider,
        providers = EXCLUDED.providers, tags = EXCLUDED.tags, url_path = EXCLUDED.url_path,
        mrn = EXCLUDED.mrn,
        created_by = EXCLUDED.created_by, created_at = EXCLUDED.created_at,
        metadata = EXCLUDED.metadata;

    INSERT INTO asset_tags (asset_id, tag)
    SELECT id, unnest(tags)
    FROM inserted
    WHERE is_stub = FALSE AND tags IS NOT NULL AND array_length(tags, 1) > 0
    ON CONFLICT DO NOTHING;

    -- Only what the update changed is counted, in one order, so that updates of different assets don't wait for each other's commit.
    INSERT INTO summary_counts (dimension, key, count)
    SELECT dimension, key, SUM(n)
    FROM (
        SELECT 'entity_type' AS dimension, 'asset' AS key, -1 AS n FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'entity_type', 'asset', 1 FROM inserted WHERE is_stub = FALSE
        UNION ALL SELECT 'type', type, -1 FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'type', type, 1 FROM inserted WHERE is_stub = FALSE
        UNION ALL SELECT 'provider', unnest(providers), -1 FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'provider', unnest(providers), 1 FROM inserted WHERE is_stub = FALSE
        UNION ALL SELECT 'tag', unnest(tags), -1 FROM deleted WHERE is_stub = FALSE
        UNION ALL SELECT 'tag', unnest(tags), 1 FROM inserted WHERE is_stub = FALSE
    ) changes
    WHERE key IS NOT NULL
    GROUP BY dimension, key
    HAVING SUM(n) <> 0
    ORDER BY dimension, key
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    DELETE FROM search_index
    WHERE type = 'asset' AND entity_id IN (SELECT id FROM inserted WHERE is_stub = TRUE);

    RETURN NULL;
END;
$function$;

-- New and deleted assets count in that same order. Until now every write took the total of all assets first, which kept two that share tags from locking each other out.
CREATE OR REPLACE FUNCTION sync_asset_search_on_insert()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
BEGIN
    INSERT INTO search_index (
        type, entity_id, name, description, search_text, updated_at,
        asset_type, primary_provider, providers, tags, url_path, mrn,
        created_by, created_at, metadata
    )
    SELECT
        'asset', id, name, COALESCE(user_description, description),
        search_text, updated_at,
        type, providers[1], providers, tags,
        '/discover/' || COALESCE(SUBSTRING(mrn FROM '^mrn://asset/(.+)$'), LOWER(type) || '/unknown/' || id),
        mrn,
        created_by, created_at, metadata
    FROM inserted
    WHERE is_stub = FALSE
    ON CONFLICT (type, entity_id) DO UPDATE SET
        name = EXCLUDED.name, description = EXCLUDED.description,
        search_text = EXCLUDED.search_text, updated_at = EXCLUDED.updated_at,
        asset_type = EXCLUDED.asset_type, primary_provider = EXCLUDED.primary_provider,
        providers = EXCLUDED.providers, tags = EXCLUDED.tags, url_path = EXCLUDED.url_path,
        mrn = EXCLUDED.mrn,
        created_by = EXCLUDED.created_by, created_at = EXCLUDED.created_at,
        metadata = EXCLUDED.metadata;

    INSERT INTO asset_tags (asset_id, tag)
    SELECT id, unnest(tags)
    FROM inserted
    WHERE is_stub = FALSE AND tags IS NOT NULL AND array_length(tags, 1) > 0
    ON CONFLICT DO NOTHING;

    INSERT INTO summary_counts (dimension, key, count)
    SELECT dimension, key, SUM(n)
    FROM (
        SELECT 'entity_type' AS dimension, 'asset' AS key, 1 AS n FROM inserted WHERE is_stub = FALSE
        UNION ALL SELECT 'type', type, 1 FROM inserted WHERE is_stub = FALSE
        UNION ALL SELECT 'provider', unnest(providers), 1 FROM inserted WHERE is_stub = FALSE
        UNION ALL SELECT 'tag', unnest(tags), 1 FROM inserted WHERE is_stub = FALSE
    ) changes
    WHERE key IS NOT NULL
    GROUP BY dimension, key
    ORDER BY dimension, key
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    RETURN NULL;
END;
$function$;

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

---- create above / drop below ----

CREATE OR REPLACE FUNCTION sync_asset_search_on_insert()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
BEGIN
    INSERT INTO search_index (
        type, entity_id, name, description, search_text, updated_at,
        asset_type, primary_provider, providers, tags, url_path, mrn,
        created_by, created_at, metadata
    )
    SELECT
        'asset', id, name, COALESCE(user_description, description),
        search_text, updated_at,
        type, providers[1], providers, tags,
        '/discover/' || COALESCE(SUBSTRING(mrn FROM '^mrn://asset/(.+)$'), LOWER(type) || '/unknown/' || id),
        mrn,
        created_by, created_at, metadata
    FROM inserted
    WHERE is_stub = FALSE
    ON CONFLICT (type, entity_id) DO UPDATE SET
        name = EXCLUDED.name, description = EXCLUDED.description,
        search_text = EXCLUDED.search_text, updated_at = EXCLUDED.updated_at,
        asset_type = EXCLUDED.asset_type, primary_provider = EXCLUDED.primary_provider,
        providers = EXCLUDED.providers, tags = EXCLUDED.tags, url_path = EXCLUDED.url_path,
        mrn = EXCLUDED.mrn,
        created_by = EXCLUDED.created_by, created_at = EXCLUDED.created_at,
        metadata = EXCLUDED.metadata;

    INSERT INTO asset_tags (asset_id, tag)
    SELECT id, unnest(tags)
    FROM inserted
    WHERE is_stub = FALSE AND tags IS NOT NULL AND array_length(tags, 1) > 0
    ON CONFLICT DO NOTHING;

    -- entity_type count
    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'entity_type', 'asset', COUNT(*)
    FROM inserted
    WHERE is_stub = FALSE
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    -- type dimension
    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'type', type, COUNT(*)
    FROM inserted
    WHERE is_stub = FALSE AND type IS NOT NULL
    GROUP BY type
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    -- provider dimension
    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'provider', unnest(providers), COUNT(*)
    FROM inserted
    WHERE is_stub = FALSE AND providers IS NOT NULL AND array_length(providers, 1) > 0
    GROUP BY unnest(providers)
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    -- tag dimension
    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'tag', unnest(tags), COUNT(*)
    FROM inserted
    WHERE is_stub = FALSE AND tags IS NOT NULL AND array_length(tags, 1) > 0
    GROUP BY unnest(tags)
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    RETURN NULL;
END;
$function$;

CREATE OR REPLACE FUNCTION sync_asset_search_on_delete()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
BEGIN
    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'entity_type', 'asset', -COUNT(*)
    FROM deleted
    WHERE is_stub = FALSE
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'type', type, -COUNT(*)
    FROM deleted
    WHERE is_stub = FALSE AND type IS NOT NULL
    GROUP BY type
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'provider', unnest(providers), -COUNT(*)
    FROM deleted
    WHERE is_stub = FALSE AND providers IS NOT NULL AND array_length(providers, 1) > 0
    GROUP BY unnest(providers)
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'tag', unnest(tags), -COUNT(*)
    FROM deleted
    WHERE is_stub = FALSE AND tags IS NOT NULL AND array_length(tags, 1) > 0
    GROUP BY unnest(tags)
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    DELETE FROM search_index WHERE type = 'asset' AND entity_id IN (SELECT id FROM deleted);
    DELETE FROM asset_tags WHERE asset_id IN (SELECT id FROM deleted);

    RETURN NULL;
END;
$function$;

CREATE OR REPLACE FUNCTION sync_asset_search_on_update()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
BEGIN
    -- Decrement old counts
    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'entity_type', 'asset', -COUNT(*)
    FROM deleted
    WHERE is_stub = FALSE
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'type', type, -COUNT(*)
    FROM deleted
    WHERE is_stub = FALSE AND type IS NOT NULL
    GROUP BY type
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'provider', unnest(providers), -COUNT(*)
    FROM deleted
    WHERE is_stub = FALSE AND providers IS NOT NULL AND array_length(providers, 1) > 0
    GROUP BY unnest(providers)
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'tag', unnest(tags), -COUNT(*)
    FROM deleted
    WHERE is_stub = FALSE AND tags IS NOT NULL AND array_length(tags, 1) > 0
    GROUP BY unnest(tags)
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    DELETE FROM asset_tags WHERE asset_id IN (SELECT id FROM deleted);

    -- Insert new data
    INSERT INTO search_index (
        type, entity_id, name, description, search_text, updated_at,
        asset_type, primary_provider, providers, tags, url_path, mrn,
        created_by, created_at, metadata
    )
    SELECT
        'asset', id, name, COALESCE(user_description, description),
        search_text, updated_at,
        type, providers[1], providers, tags,
        '/discover/' || COALESCE(SUBSTRING(mrn FROM '^mrn://asset/(.+)$'), LOWER(type) || '/unknown/' || id),
        mrn,
        created_by, created_at, metadata
    FROM inserted
    WHERE is_stub = FALSE
    ON CONFLICT (type, entity_id) DO UPDATE SET
        name = EXCLUDED.name, description = EXCLUDED.description,
        search_text = EXCLUDED.search_text, updated_at = EXCLUDED.updated_at,
        asset_type = EXCLUDED.asset_type, primary_provider = EXCLUDED.primary_provider,
        providers = EXCLUDED.providers, tags = EXCLUDED.tags, url_path = EXCLUDED.url_path,
        mrn = EXCLUDED.mrn,
        created_by = EXCLUDED.created_by, created_at = EXCLUDED.created_at,
        metadata = EXCLUDED.metadata;

    INSERT INTO asset_tags (asset_id, tag)
    SELECT id, unnest(tags)
    FROM inserted
    WHERE is_stub = FALSE AND tags IS NOT NULL AND array_length(tags, 1) > 0
    ON CONFLICT DO NOTHING;

    -- Increment new counts
    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'entity_type', 'asset', COUNT(*)
    FROM inserted
    WHERE is_stub = FALSE
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'type', type, COUNT(*)
    FROM inserted
    WHERE is_stub = FALSE AND type IS NOT NULL
    GROUP BY type
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'provider', unnest(providers), COUNT(*)
    FROM inserted
    WHERE is_stub = FALSE AND providers IS NOT NULL AND array_length(providers, 1) > 0
    GROUP BY unnest(providers)
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    INSERT INTO summary_counts (dimension, key, count)
    SELECT 'tag', unnest(tags), COUNT(*)
    FROM inserted
    WHERE is_stub = FALSE AND tags IS NOT NULL AND array_length(tags, 1) > 0
    GROUP BY unnest(tags)
    ON CONFLICT (dimension, key) DO UPDATE SET count = summary_counts.count + EXCLUDED.count;

    DELETE FROM search_index
    WHERE type = 'asset' AND entity_id IN (SELECT id FROM inserted WHERE is_stub = TRUE);

    RETURN NULL;
END;
$function$;
