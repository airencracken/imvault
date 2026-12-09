-- "On this day" shows a member photos they took on today's date in earlier
-- years, at the top of their own gallery. Memories are not always welcome, so
-- each account can turn it off; a missing row means on.

CREATE TABLE library_preferences (
    user_id     INTEGER PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    on_this_day INTEGER NOT NULL DEFAULT 1 CHECK (on_this_day IN (0, 1))
);
