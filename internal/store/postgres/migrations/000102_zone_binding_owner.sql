-- A zone binding records which community plugin reported it, so a community plugin can only ever change the bindings it made itself; every binding a core plugin or an administrator made, and every one from before this column, has an empty owner.
ALTER TABLE zone_bindings ADD COLUMN IF NOT EXISTS bound_by TEXT NOT NULL DEFAULT '';

---- create above / drop below ----

ALTER TABLE zone_bindings DROP COLUMN IF EXISTS bound_by;
