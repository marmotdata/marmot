-- What rests on a place, what of it isn't understood and what links its own places, worked out for the places that are shown.
ALTER TABLE land_places ADD COLUMN IF NOT EXISTS marks JSONB;
-- The things of a place that are told of by themselves, for a place without places of its own.
ALTER TABLE land_places ADD COLUMN IF NOT EXISTS named JSONB;
-- Of the land alone: a number that goes up whenever an answer about it would differ, when its marks were worked out last and how long that took.
ALTER TABLE land_places ADD COLUMN IF NOT EXISTS revision BIGINT NOT NULL DEFAULT 0;
ALTER TABLE land_places ADD COLUMN IF NOT EXISTS marked_at TIMESTAMPTZ;
ALTER TABLE land_places ADD COLUMN IF NOT EXISTS marked_in_ms INTEGER NOT NULL DEFAULT 0;

---- create above / drop below ----

ALTER TABLE land_places DROP COLUMN IF EXISTS marked_in_ms;
ALTER TABLE land_places DROP COLUMN IF EXISTS marked_at;
ALTER TABLE land_places DROP COLUMN IF EXISTS revision;
ALTER TABLE land_places DROP COLUMN IF EXISTS named;
ALTER TABLE land_places DROP COLUMN IF EXISTS marks;
