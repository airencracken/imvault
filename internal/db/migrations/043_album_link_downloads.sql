-- A share link can let its guests download the album as a zip. Whoever makes
-- the link decides, and it is off unless they tick it: a link made before
-- this existed, or without the box ticked, shows the album and nothing more
-- than it already did.

ALTER TABLE album_links ADD COLUMN allow_download INTEGER NOT NULL DEFAULT 0
    CHECK (allow_download IN (0, 1));
