-- The selected artwork is read from the TV (get_current_artwork and
-- image_selected), which is authoritative once the TV has been signed in to a
-- Samsung account (docs/tv-api.md §5 "Selecting artwork"). vigo keeps no copy.
DROP TABLE selection;
