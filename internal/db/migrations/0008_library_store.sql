-- vigo is the primary store of its artworks and the TV a cache of it
-- (docs/design.md "Art library and sources"): image bytes move into the
-- database, every artwork belongs to one source, gets a generated name and
-- an optional title, and TV sync follows want_on_tv.

-- Artworks from sources were files; their bytes are not in the database,
-- so they go, and their sources' files are imported again. The copies vigo
-- uploaded stay on the TV and are listed as other TV uploads.
DELETE FROM tv_deletions WHERE artwork_id NOT LIKE 'tv:%';
DELETE FROM artworks WHERE hash IS NOT NULL;
DELETE FROM source_items;
-- The source is a column now, not a tag.
DELETE FROM artwork_tags WHERE tag LIKE 'source/%';

ALTER TABLE artworks
    DROP COLUMN linked,
    DROP COLUMN tv_deleted_at,
    -- art-store, tv (other TV uploads), upload, or a file source's id.
    ADD COLUMN source_id     text,
    -- Generated: UPLOAD-<hex> for artworks in vigo, the content id for
    -- TV-only ones. Never changes.
    ADD COLUMN name          text,
    -- Set by the user, for artworks in vigo only.
    ADD COLUMN title         text CHECK (title IS NULL OR (title = btrim(title) AND char_length(title) BETWEEN 1 AND 120)),
    -- The user wants the artwork on the TV; TV sync makes it so.
    ADD COLUMN want_on_tv    boolean NOT NULL DEFAULT false,
    -- Size of the artwork as it would be uploaded to the TV, for the TV
    -- storage limit.
    ADD COLUMN tv_size_bytes bigint  NOT NULL DEFAULT 0 CHECK (tv_size_bytes >= 0),
    -- Deleted in vigo; the row stays until its TV copy is deleted.
    ADD COLUMN deleted_at    timestamptz;

UPDATE artworks a SET name = a.tv_content_id,
       source_id = CASE WHEN t.content_type = 'mobile' THEN 'tv' ELSE 'art-store' END
FROM tv_items t WHERE t.content_id = a.tv_content_id;
UPDATE artworks SET name = substr(id, 4), source_id = 'art-store' WHERE name IS NULL;

ALTER TABLE artworks
    ALTER COLUMN source_id SET NOT NULL,
    ALTER COLUMN name SET NOT NULL;
CREATE UNIQUE INDEX artworks_name ON artworks (name);
CREATE UNIQUE INDEX artworks_title ON artworks (lower(title)) WHERE title IS NOT NULL;
CREATE INDEX artworks_source ON artworks (source_id);

-- The image of every artwork in vigo, as imported. JPEG and PNG are
-- already compressed: store out of line without trying to compress them
-- again.
CREATE TABLE artwork_images (
    artwork_id text  PRIMARY KEY REFERENCES artworks (id) ON DELETE CASCADE,
    format     text  NOT NULL CHECK (format IN ('jpeg', 'png')),
    data       bytea NOT NULL
);
ALTER TABLE artwork_images ALTER COLUMN data SET STORAGE EXTERNAL;

-- File sources are imported, never written: source_items records what each
-- scan has read, so a file is imported once.
ALTER TABLE source_items DROP COLUMN width, DROP COLUMN height;
