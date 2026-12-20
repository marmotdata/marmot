-- The workspace and its people, written once Outline has migrated the database. Outline signs people in only through an identity provider or email, neither of which a test stack has, so the API keys are written here: Outline stores a key as the SHA-256 of its secret. Ada is an admin whose full-access key seeds the rest through the API; Grace is a member whose read-scoped key the plugin uses, as the README advises.
INSERT INTO teams (id, name, "createdAt", "updatedAt")
VALUES ('11111111-1111-4111-8111-111111111111', 'Acme', now(), now());

INSERT INTO users (id, email, name, "createdAt", "updatedAt", "teamId", role) VALUES
  ('22222222-2222-4222-8222-222222222222', 'ada@example.com', 'Ada Lovelace', now(), now(), '11111111-1111-4111-8111-111111111111', 'admin'),
  ('33333333-3333-4333-8333-333333333333', 'grace@example.com', 'Grace Hopper', now(), now(), '11111111-1111-4111-8111-111111111111', 'member');

INSERT INTO "apiKeys" (id, name, "userId", "createdAt", "updatedAt", hash, last4, scope) VALUES
  ('44444444-4444-4444-8444-444444444444', 'seed', '22222222-2222-4222-8222-222222222222', now(), now(),
   encode(sha256('ol_api_e2eadminkey000000000000000000000000000'::bytea), 'hex'), '0000', NULL),
  ('55555555-5555-4555-8555-555555555555', 'marmot', '33333333-3333-4333-8333-333333333333', now(), now(),
   encode(sha256('ol_api_e2ereaderkey00000000000000000000000000'::bytea), 'hex'), '0000', '{read}');
