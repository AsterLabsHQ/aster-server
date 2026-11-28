ALTER TABLE spaces
    ADD COLUMN icon_key text NOT NULL DEFAULT ''
        CHECK (icon_key IN ('', 'building', 'code', 'film', 'layers', 'rocket', 'shapes')),
    ADD COLUMN base_time_zone text NOT NULL DEFAULT 'UTC'
        CHECK (char_length(base_time_zone) BETWEEN 1 AND 128),
    ADD COLUMN show_late_nodes boolean NOT NULL DEFAULT false,
    ADD COLUMN settings_revision bigint NOT NULL DEFAULT 1
        CHECK (settings_revision > 0);
