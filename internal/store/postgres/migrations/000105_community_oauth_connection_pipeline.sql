-- Binds a community plugin's OAuth connection to the first pipeline that uses it, so a grant copied into another pipeline's config is refused.
ALTER TABLE community_oauth_connections ADD COLUMN IF NOT EXISTS schedule_id UUID;

---- create above / drop below ----

ALTER TABLE community_oauth_connections DROP COLUMN IF EXISTS schedule_id;
