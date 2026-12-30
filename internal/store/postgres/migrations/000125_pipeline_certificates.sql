-- The certificate a pipeline was last told to trust, by whom and when; kept when the setting is emptied and all empty when it never trusted one.
ALTER TABLE ingestion_schedules ADD COLUMN IF NOT EXISTS certificate_fingerprint VARCHAR(255);
ALTER TABLE ingestion_schedules ADD COLUMN IF NOT EXISTS certificate_trusted_by VARCHAR(255);
ALTER TABLE ingestion_schedules ADD COLUMN IF NOT EXISTS certificate_trusted_at TIMESTAMPTZ;

-- Whether a run stopped because the source showed a certificate that is not trusted, so that the pipeline's page can lead to where a person checks it.
ALTER TABLE ingestion_job_runs ADD COLUMN IF NOT EXISTS certificate_not_trusted BOOLEAN NOT NULL DEFAULT FALSE;

---- create above / drop below ----

ALTER TABLE ingestion_job_runs DROP COLUMN IF EXISTS certificate_not_trusted;
ALTER TABLE ingestion_schedules DROP COLUMN IF EXISTS certificate_trusted_at;
ALTER TABLE ingestion_schedules DROP COLUMN IF EXISTS certificate_trusted_by;
ALTER TABLE ingestion_schedules DROP COLUMN IF EXISTS certificate_fingerprint;
