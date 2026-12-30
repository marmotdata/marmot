-- The private GitHub repositories somebody chose for a pipeline's tools to read, by GitHub's own ids so that a renamed or transferred one is not taken for another. Only a pipeline that signs in through a GitHub connection goes by them.
ALTER TABLE pipeline_tools ADD COLUMN IF NOT EXISTS private_repos BIGINT[] NOT NULL DEFAULT '{}';

---- create above / drop below ----

ALTER TABLE pipeline_tools DROP COLUMN IF EXISTS private_repos;
