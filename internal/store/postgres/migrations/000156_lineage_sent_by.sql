-- Whose run or call sent a link: "schedule:<id>" for a pipeline Marmot runs, "<principal type>:<id>" for anybody else. declared_by has the pipeline's name, which whoever starts a run chooses. It is empty for a link nobody has sent since this column is here.
ALTER TABLE lineage_edges ADD COLUMN IF NOT EXISTS sent_by TEXT;

---- create above / drop below ----

ALTER TABLE lineage_edges DROP COLUMN IF EXISTS sent_by;
