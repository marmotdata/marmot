-- When a writer last said something else about an asset than before. Of two sources of one rank the one that changed last is believed, so an unchanged run takes nothing from the other. NULL means not since this column came, and then first_seen_at stands for it.
ALTER TABLE asset_contributions ADD COLUMN IF NOT EXISTS changed_at TIMESTAMPTZ;

---- create above / drop below ----

ALTER TABLE asset_contributions DROP COLUMN IF EXISTS changed_at;
