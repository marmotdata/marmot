-- Whose run or call sent a link: "schedule:<id>" for a pipeline Marmot runs, "<principal type>:<id>" for anybody else. declared_by has the pipeline's name, which whoever starts a run chooses. It is empty for a link nobody has sent since this column is here.
ALTER TABLE lineage_edges ADD COLUMN IF NOT EXISTS sent_by TEXT;

-- Types are in capitals from here on, since a reader that asks for CONTAINS or FOREIGN_KEY doesn't find one in small letters.
UPDATE lineage_edges SET type = COALESCE(NULLIF(LEFT(UPPER(BTRIM(type)), 40), ''), 'DIRECT') WHERE origin = 'declared' AND type <> UPPER(BTRIM(type));

---- create above / drop below ----

ALTER TABLE lineage_edges DROP COLUMN IF EXISTS sent_by;
