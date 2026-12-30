-- The language models an instance connects to, for the assistant and agents. Each speaks the OpenAI-compatible chat completions protocol or the Anthropic Messages protocol; its API key is stored encrypted with the server encryption key and never returned by the API. The defaults for chat and for agents live in instance_settings under models.defaults.
CREATE TABLE IF NOT EXISTS model_connections (
    id                    UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    name                  TEXT NOT NULL,
    protocol              TEXT NOT NULL CHECK (protocol IN ('openai', 'anthropic')),
    base_url              TEXT NOT NULL DEFAULT '',
    model                 TEXT NOT NULL,
    context_tokens        INTEGER NOT NULL CHECK (context_tokens > 0),
    max_output_tokens     INTEGER NOT NULL DEFAULT 0 CHECK (max_output_tokens >= 0),
    effort                TEXT NOT NULL DEFAULT '',
    input_price_per_mtok  NUMERIC(12, 4) CHECK (input_price_per_mtok >= 0),
    output_price_per_mtok NUMERIC(12, 4) CHECK (output_price_per_mtok >= 0),
    api_key_encrypted     TEXT,
    last_test_at          TIMESTAMPTZ,
    last_test_ok          BOOLEAN,
    last_test_message     TEXT NOT NULL DEFAULT '',
    created_by            VARCHAR(255) NOT NULL DEFAULT '',
    created_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS model_connections_name_key ON model_connections (lower(name));

INSERT INTO permissions (name, description, resource_type, action) VALUES
    ('view_models', 'See which language models are connected', 'models', 'view'),
    ('manage_models', 'Connect language models and choose the defaults', 'models', 'manage')
ON CONFLICT (name) DO NOTHING;

INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id FROM roles r, permissions p
WHERE (r.name = 'admin' AND p.name IN ('view_models', 'manage_models'))
   OR (r.name = 'user' AND p.name = 'view_models')
ON CONFLICT DO NOTHING;

---- create above / drop below ----

DELETE FROM role_permissions
 WHERE permission_id IN (SELECT id FROM permissions WHERE name IN ('view_models', 'manage_models'));
DELETE FROM permissions WHERE name IN ('view_models', 'manage_models');
DELETE FROM instance_settings WHERE key = 'models.defaults';
DROP TABLE IF EXISTS model_connections;
