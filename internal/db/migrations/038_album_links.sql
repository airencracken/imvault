-- Album share links: a code that lets somebody without an account look at one
-- album until a deadline.
--
-- The code is kept the way invitations and API keys are: the prefix in the
-- clear so a visit touches one row, the rest as a digest, so a database leak
-- does not hand out albums. Every link expires; revoking keeps the row so the
-- owner can see what was shared and when it stopped.
--
-- A link belongs to the account that made it. If that account goes, so do its
-- links, which is also why a link only ever shows the creator's own files and
-- files that are public anyway: nobody can share a contributor's members-only
-- photo with a stranger.

CREATE TABLE album_links (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    album_id    INTEGER NOT NULL REFERENCES albums (id) ON DELETE CASCADE,
    created_by  INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    prefix      TEXT    NOT NULL UNIQUE,
    code_hash   TEXT    NOT NULL,
    label       TEXT    NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL CHECK (expires_at > created_at),
    revoked_at  INTEGER
);

CREATE INDEX idx_album_links_album ON album_links (album_id, created_at DESC);
