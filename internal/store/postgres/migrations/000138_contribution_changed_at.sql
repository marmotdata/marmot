-- When a writer last said something else about an asset than before. Of two sources of one rank the one that changed last is believed, so an unchanged run takes nothing from the other. NULL means not since this column came, and then first_seen_at stands for it.
ALTER TABLE asset_contributions ADD COLUMN IF NOT EXISTS changed_at TIMESTAMPTZ;

-- Set once another pipeline finds an asset that a since deleted pipeline described. What the deleted one said then only counts where no other source says anything.
ALTER TABLE asset_contributions ADD COLUMN IF NOT EXISTS past BOOLEAN NOT NULL DEFAULT false;

---- create above / drop below ----

ALTER TABLE asset_contributions DROP COLUMN IF EXISTS past;
ALTER TABLE asset_contributions DROP COLUMN IF EXISTS changed_at;
