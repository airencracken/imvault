-- What each key's owner approved. Terms 1 is their own photos, albums, tags
-- and trash, the wording every key made before this had. Searching also finds
-- albums other people share, so those keys cannot search until their owner
-- connects again or makes a new one.
ALTER TABLE api_keys ADD COLUMN terms INTEGER NOT NULL DEFAULT 1 CHECK (terms >= 1);
