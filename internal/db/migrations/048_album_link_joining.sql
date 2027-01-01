-- A share link can let its guests join. Whoever makes the link decides, and
-- both are off unless they choose one. ask_to_join leads to the request form,
-- which an administrator still answers. invite_places lets that many people
-- make an account straight away, through an ordinary invitation tied to the
-- link, so the invitation list, limits and attribution all apply to it.

ALTER TABLE album_links ADD COLUMN ask_to_join INTEGER NOT NULL DEFAULT 0
    CHECK (ask_to_join IN (0, 1));
ALTER TABLE album_links ADD COLUMN invite_places INTEGER NOT NULL DEFAULT 0
    CHECK (typeof(invite_places) = 'integer' AND invite_places BETWEEN 0 AND 25);

ALTER TABLE invites ADD COLUMN album_link_id INTEGER REFERENCES album_links (id) ON DELETE CASCADE;
CREATE UNIQUE INDEX idx_invites_album_link ON invites (album_link_id) WHERE album_link_id IS NOT NULL;

-- The invitation ends with its link, whichever way the link is revoked.
CREATE TRIGGER album_link_invitation_ends AFTER UPDATE OF revoked_at ON album_links
WHEN NEW.revoked_at IS NOT NULL AND OLD.revoked_at IS NULL
BEGIN
    UPDATE invites SET revoked_at = NEW.revoked_at WHERE album_link_id = NEW.id AND revoked_at IS NULL;
END;
