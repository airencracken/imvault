-- Indexes for libraries with tens of thousands of files, found with the scale
-- test (`make test-scale`).
--
-- Listings order by upload time and then by id, so two files uploaded in the
-- same second still come out in a stable order. The old indexes stopped at the
-- time, which left SQLite sorting every one of an owner's files to show the
-- first page of their gallery. Ending them with the id lets a page be read
-- straight off the index.
DROP INDEX idx_files_user_created;
CREATE INDEX idx_files_user_created ON files (user_id, created_at DESC, id DESC);
DROP INDEX idx_files_created;
CREATE INDEX idx_files_created ON files (created_at DESC, id DESC);

-- An owner's files by content: duplicate review groups by it, an upload
-- checks for an identical one, and "On this day" joins from a date to it.
-- The remaining columns let those checks, and the copy counts, skip the
-- table.
CREATE INDEX files_owner_hash ON files (user_id, sha256, trashed_at, expires_at, created_at, id);

-- "On this day" looks up photos by the month and day they were taken, across
-- years. Capture dates are text, "YYYY-MM-DDTHH:MM:SS", so the month and day
-- are characters 6 to 10.
CREATE INDEX blobs_month_day ON blobs (substr(taken_at, 6, 5), taken_at)
    WHERE length(taken_at) >= 10;
