-- What the picture nets made of each photo's preview: 512 numbers of one byte
-- that are near those of similar photos and of words that fit it, and where
-- faces are. They never say whose face it is. Every value can be worked out
-- again. A row without numbers says that the photo was tried and could not be
-- read.
CREATE TABLE photo_sights (
    sha256 TEXT PRIMARY KEY REFERENCES blobs(sha256) ON DELETE CASCADE,
    preview_key TEXT NOT NULL,
    version INTEGER NOT NULL CHECK (version >= 1),
    meaning BLOB CHECK (meaning IS NULL OR (typeof(meaning) = 'blob' AND length(meaning) = 512))
);

-- Places are parts of the picture's width and height, surest face first.
CREATE TABLE photo_faces (
    sha256 TEXT NOT NULL REFERENCES photo_sights(sha256) ON DELETE CASCADE,
    place INTEGER NOT NULL CHECK (place >= 0),
    x REAL NOT NULL CHECK (x BETWEEN 0 AND 1),
    y REAL NOT NULL CHECK (y BETWEEN 0 AND 1),
    width REAL NOT NULL CHECK (width > 0 AND width <= 1),
    height REAL NOT NULL CHECK (height > 0 AND height <= 1),
    sure REAL NOT NULL CHECK (sure BETWEEN 0 AND 1),
    PRIMARY KEY (sha256, place)
) WITHOUT ROWID;
