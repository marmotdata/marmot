-- Every workload identity token Marmot mints, without the token: what it
-- named, for which audience and operation, and its jti, so a token a system
-- accepted can be traced to the call it was minted for. Append-only.
CREATE TABLE IF NOT EXISTS workload_identity_mints (
    id BIGSERIAL PRIMARY KEY,
    minted_at TIMESTAMPTZ NOT NULL,
    jti TEXT NOT NULL,
    key_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    subject TEXT NOT NULL,
    audience TEXT NOT NULL,
    operation TEXT NOT NULL,
    actor TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS workload_identity_mints_subject_idx ON workload_identity_mints (subject, minted_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS workload_identity_mints_jti_idx ON workload_identity_mints (jti);

CREATE OR REPLACE FUNCTION workload_identity_mints_append_only()
RETURNS TRIGGER AS $$
BEGIN
    RAISE EXCEPTION 'workload_identity_mints is append-only';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS workload_identity_mints_append_only ON workload_identity_mints;
CREATE TRIGGER workload_identity_mints_append_only
BEFORE UPDATE OR DELETE ON workload_identity_mints
FOR EACH ROW EXECUTE FUNCTION workload_identity_mints_append_only();

---- create above / drop below ----

DROP TRIGGER IF EXISTS workload_identity_mints_append_only ON workload_identity_mints;
DROP FUNCTION IF EXISTS workload_identity_mints_append_only();
DROP TABLE IF EXISTS workload_identity_mints;
