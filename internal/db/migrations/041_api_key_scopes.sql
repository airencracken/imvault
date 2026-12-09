-- API keys hold scopes: "read", "upload" and "write", stored in comfylib
-- apiscope's canonical form (declared names, sorted, separated by single
-- spaces). Keys issued before scopes existed could do everything, so they
-- keep all three and nothing that worked stops working.
--
-- The CHECK keeps the column in that shape: lowercase names, single spaces,
-- nothing empty. Which names exist is the application's business; a row it
-- cannot read is treated as an invalid key, so an unknown name fails closed.

ALTER TABLE api_keys ADD COLUMN scopes TEXT NOT NULL DEFAULT 'read upload write'
    CHECK (
        length(scopes) BETWEEN 1 AND 256
        -- length() of text stops at a NUL; of a blob it counts bytes. They
        -- agree only for plain ASCII with no NUL hidden past what GLOB sees.
        AND length(CAST(scopes AS BLOB)) = length(scopes)
        AND scopes NOT GLOB '*[^a-z0-9 _-]*'
        -- Starts with a letter, every space is followed by a letter (so no
        -- doubled spaces), and nothing trails.
        AND scopes GLOB '[a-z]*'
        AND scopes NOT GLOB '* [^a-z]*'
        AND scopes NOT GLOB '* '
    );
