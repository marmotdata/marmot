-- Whether a model may be sent personal and confidential data, as somebody chose for that connection. Empty where nobody has, and then its location decides, as before.
ALTER TABLE model_connections ADD COLUMN IF NOT EXISTS private_data TEXT NOT NULL DEFAULT ''
    CONSTRAINT model_connections_private_data_check CHECK (private_data IN ('', 'allowed', 'withheld'));

---- create above / drop below ----

ALTER TABLE model_connections DROP COLUMN IF EXISTS private_data;
