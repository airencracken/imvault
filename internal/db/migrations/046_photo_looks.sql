-- How each photo looks, measured on its preview: a hash and a small grid of
-- brightness to find copies saved again or resized, and how sharp it is. Every
-- value can be worked out again. A row with neither says that the picture was
-- looked at and cannot be compared or judged, such as a blank one.
CREATE TABLE photo_looks (
    sha256 TEXT PRIMARY KEY REFERENCES blobs(sha256) ON DELETE CASCADE,
    preview_key TEXT NOT NULL,
    version INTEGER NOT NULL CHECK (version >= 1),
    hash INTEGER,
    grid BLOB CHECK (grid IS NULL OR length(grid) = 256),
    sharp REAL CHECK (sharp IS NULL OR sharp BETWEEN 0 AND 1),
    CHECK ((hash IS NULL) = (grid IS NULL))
);
-- Comparing a whole library reads only this.
CREATE INDEX photo_looks_hash ON photo_looks (sha256, version, hash);
CREATE INDEX photo_looks_sharp ON photo_looks (sharp) WHERE sharp IS NOT NULL;

-- Photos a member said are not copies of each other, and ones they said are
-- fine although they looked blurry. By content, so an answer holds for every
-- copy and survives uploading it again while any copy is kept.
CREATE TABLE photos_different (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    first TEXT NOT NULL REFERENCES blobs(sha256) ON DELETE CASCADE,
    second TEXT NOT NULL REFERENCES blobs(sha256) ON DELETE CASCADE,
    PRIMARY KEY (user_id, first, second),
    CHECK (first < second)
) WITHOUT ROWID;
CREATE INDEX photos_different_first ON photos_different (first);
CREATE INDEX photos_different_second ON photos_different (second);
CREATE TABLE photos_fine (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    sha256 TEXT NOT NULL REFERENCES blobs(sha256) ON DELETE CASCADE,
    PRIMARY KEY (user_id, sha256)
) WITHOUT ROWID;
CREATE INDEX photos_fine_content ON photos_fine (sha256);
