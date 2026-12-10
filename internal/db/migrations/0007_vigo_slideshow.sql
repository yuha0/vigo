-- vigo slideshow (docs/design.md "Slideshows"). Membership is a property of
-- the artwork: its position in the play order, 1 first, kept 1..n; 0 is not
-- in the slideshow. Positions are unique, checked at commit so a whole
-- renumbering can happen in one transaction.
ALTER TABLE artworks
    ADD COLUMN vigo_slideshow_position integer NOT NULL DEFAULT 0 CHECK (vigo_slideshow_position >= 0),
    ADD CONSTRAINT artworks_vigo_slideshow_position_unique
        EXCLUDE USING btree (vigo_slideshow_position WITH =) WHERE (vigo_slideshow_position > 0)
        DEFERRABLE INITIALLY DEFERRED;

-- Runtime configuration is one JSON document of sections ("tv",
-- "vigo_slideshow"), so a new setting needs no schema change. The old
-- columns' values are not carried over.
DROP TABLE config;
CREATE TABLE config (
    id         smallint    PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    settings   jsonb       NOT NULL DEFAULT '{}',
    updated_at timestamptz NOT NULL DEFAULT now()
);
