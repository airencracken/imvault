-- An album's owner can pin one of its files as the cover, which then leads the
-- album's collage ahead of the newest additions.
--
-- The pin clears itself when the file is deleted (the foreign key) or leaves
-- the album (the trigger), so a cover is always a file in the album. Each
-- viewer still sees only files they may see: a pinned file they cannot open
-- is simply left off their cover.

ALTER TABLE albums ADD COLUMN cover_file_id TEXT REFERENCES files (id) ON DELETE SET NULL;

CREATE TRIGGER album_cover_leaves_with_file
AFTER DELETE ON album_files
BEGIN
    UPDATE albums SET cover_file_id = NULL
    WHERE id = OLD.album_id AND cover_file_id = OLD.file_id;
END;
