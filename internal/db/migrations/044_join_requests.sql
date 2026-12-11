-- Requests to join (comfylib join). Somebody without an invitation can ask to
-- join; that makes a pending account, which can do nothing until an
-- administrator approves it.
--
-- An account is pending exactly while join_nonce is set: a 128-bit random
-- nonce in lowercase hexadecimal, made when the request is sent and cleared on
-- approval. Every row that exists today is an ordinary member and stays one.
ALTER TABLE users ADD COLUMN join_nonce TEXT
    CHECK (join_nonce IS NULL OR (length(join_nonce) = 32 AND join_nonce NOT GLOB '*[^0-9a-f]*'));
-- The request itself, kept after approval as the record of how the account
-- joined. NULL or empty for an account that did not join by request.
ALTER TABLE users ADD COLUMN join_requested_at INTEGER;
ALTER TABLE users ADD COLUMN join_message TEXT NOT NULL DEFAULT '' CHECK (length(join_message) <= 500);
ALTER TABLE users ADD COLUMN join_via TEXT NOT NULL DEFAULT ''
    CHECK (length(join_via) <= 32 AND join_via NOT GLOB '*[^a-z0-9-]*');
-- Set on approval: when, and by which administrator. ON DELETE SET NULL keeps
-- a reused id from ever naming the wrong approver.
ALTER TABLE users ADD COLUMN join_approved_at INTEGER;
ALTER TABLE users ADD COLUMN join_approved_by INTEGER REFERENCES users(id) ON DELETE SET NULL;

CREATE INDEX users_join_pending ON users(join_requested_at) WHERE join_nonce IS NOT NULL;

-- A pending account is an ordinary member that cannot invite anybody, and it
-- holds no credential but its password: no session, no API key and no
-- one-time token. The application refuses all of these already; the triggers
-- make the database refuse them too, so a missed check fails closed.
CREATE TRIGGER users_pending_insert_unprivileged
BEFORE INSERT ON users
WHEN NEW.join_nonce IS NOT NULL AND (NEW.role <> 'member' OR NEW.can_invite <> 0)
BEGIN
    SELECT RAISE(ABORT, 'a pending account is an ordinary member');
END;

CREATE TRIGGER users_pending_update_unprivileged
BEFORE UPDATE OF role, can_invite, join_nonce ON users
WHEN NEW.join_nonce IS NOT NULL AND (NEW.role <> 'member' OR NEW.can_invite <> 0)
BEGIN
    SELECT RAISE(ABORT, 'a pending account is an ordinary member');
END;

CREATE TRIGGER sessions_refuse_pending
BEFORE INSERT ON sessions
WHEN EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND join_nonce IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT, 'a pending account has no session');
END;

CREATE TRIGGER api_keys_refuse_pending
BEFORE INSERT ON api_keys
WHEN EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND join_nonce IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT, 'a pending account has no API key');
END;

CREATE TRIGGER auth_tokens_refuse_pending
BEFORE INSERT ON auth_tokens
WHEN EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND join_nonce IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT, 'a pending account has no one-time token');
END;

-- One sign-up mode replaces the two switches: open, requests, invite-only or
-- closed. "Closed" now refuses invitations too, which it did not before, so
-- an instance whose stored settings meant closed becomes invite-only: every
-- invitation that worked keeps working. Only an administrator who chooses
-- closed afterwards stops them.
--
-- The switches were stored as Go booleans; anything strconv.ParseBool would
-- not read was ignored, and the configuration applied instead. A row is
-- written only when the stored switches decide the mode on their own:
-- allow_signup false or invite_only true is invite-only, both readable and
-- open is open. Otherwise the old answer depended on the configuration, so
-- nothing is stored and the configuration still decides, through the same
-- mapping of the old variables.
INSERT INTO settings (key, value, updated_at)
SELECT 'signup_mode', mode, CAST(strftime('%s', 'now') AS INTEGER)
FROM (
    SELECT CASE WHEN allow_signup = 'false' OR invite_only = 'true' THEN 'invite-only'
                WHEN allow_signup = 'true' AND invite_only = 'false' THEN 'open' END AS mode
    FROM (
        SELECT
            (SELECT CASE WHEN value IN ('1', 't', 'T', 'TRUE', 'true', 'True') THEN 'true'
                         WHEN value IN ('0', 'f', 'F', 'FALSE', 'false', 'False') THEN 'false' END
             FROM settings WHERE key = 'allow_signup') AS allow_signup,
            (SELECT CASE WHEN value IN ('1', 't', 'T', 'TRUE', 'true', 'True') THEN 'true'
                         WHEN value IN ('0', 'f', 'F', 'FALSE', 'false', 'False') THEN 'false' END
             FROM settings WHERE key = 'invite_only') AS invite_only
    )
)
WHERE mode IS NOT NULL;

DELETE FROM settings WHERE key IN ('allow_signup', 'invite_only');
