CREATE TABLE photo_stacks (
    id INTEGER PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    cover_id TEXT REFERENCES files(id) ON DELETE SET NULL
);
CREATE INDEX photo_stacks_owner ON photo_stacks(user_id,id);
CREATE TABLE photo_stack_items (
    stack_id INTEGER NOT NULL REFERENCES photo_stacks(id) ON DELETE CASCADE,
    file_id TEXT NOT NULL UNIQUE REFERENCES files(id) ON DELETE CASCADE,
    PRIMARY KEY(stack_id,file_id)
) WITHOUT ROWID;
CREATE TABLE photo_fingerprints (
    sha256 TEXT PRIMARY KEY REFERENCES blobs(sha256) ON DELETE CASCADE,
    rendition TEXT NOT NULL,
    difference INTEGER NOT NULL,
    center INTEGER NOT NULL,
    color INTEGER NOT NULL
);
