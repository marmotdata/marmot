-- Signing someone out everywhere, as a new password does, also ends what their chat accounts may do for them: the links and any code not yet used are removed in the same transaction, whatever part of Marmot signs them out.
ALTER TABLE chat_link_events DROP CONSTRAINT IF EXISTS chat_link_events_method_check;
ALTER TABLE chat_link_events ADD CONSTRAINT chat_link_events_method_check CHECK (method IN ('sign_in', 'code', 'chat', 'marmot', 'admin', 'signed_out'));

CREATE OR REPLACE FUNCTION chat_links_end_with_sessions()
RETURNS TRIGGER AS $$
BEGIN
    DELETE FROM chat_link_codes WHERE user_id = NEW.id;
    WITH gone AS (DELETE FROM chat_account_links WHERE user_id = NEW.id RETURNING user_id, provider, workspace_id, external_user_id, external_name)
    INSERT INTO chat_link_events (user_id, action, method, provider, workspace_id, external_user_id, external_name)
    SELECT user_id, 'unlinked', 'signed_out', provider, workspace_id, external_user_id, external_name FROM gone;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS chat_links_end_with_sessions ON users;
CREATE TRIGGER chat_links_end_with_sessions
AFTER UPDATE OF sessions_invalidated_at ON users
FOR EACH ROW WHEN (NEW.sessions_invalidated_at IS DISTINCT FROM OLD.sessions_invalidated_at)
EXECUTE FUNCTION chat_links_end_with_sessions();

---- create above / drop below ----

DROP TRIGGER IF EXISTS chat_links_end_with_sessions ON users;
DROP FUNCTION IF EXISTS chat_links_end_with_sessions();

-- Rows of that kind stay, since the record is never changed, so the earlier check is put back for new rows only.
ALTER TABLE chat_link_events DROP CONSTRAINT IF EXISTS chat_link_events_method_check;
ALTER TABLE chat_link_events ADD CONSTRAINT chat_link_events_method_check CHECK (method IN ('sign_in', 'code', 'chat', 'marmot', 'admin')) NOT VALID;
