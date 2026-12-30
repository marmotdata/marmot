-- Whether a marker is kept under the one name its field has everywhere. The schema tab used to call a field by the last part of a name that has dots in it and to put an Avro record's name before others, so what is there already, and what the previous release still writes, may mean more fields than the one of that name.
ALTER TABLE asset_field_annotations ADD COLUMN IF NOT EXISTS placed BOOLEAN NOT NULL DEFAULT false;

---- create above / drop below ----

ALTER TABLE asset_field_annotations DROP COLUMN IF EXISTS placed;
