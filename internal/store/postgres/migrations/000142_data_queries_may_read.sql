-- How many bytes a statement of Marmot's own may read of a source that bills by use, which add up to the most it may in a day.
ALTER TABLE data_queries ADD COLUMN IF NOT EXISTS may_read BIGINT;

---- create above / drop below ----

ALTER TABLE data_queries DROP COLUMN IF EXISTS may_read;
