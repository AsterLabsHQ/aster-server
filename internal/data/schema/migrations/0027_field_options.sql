-- aster:phase=expand
-- Option lifecycle and hierarchy on field_options, and display number format on field_defs.
ALTER TABLE field_options
    ADD COLUMN disabled boolean NOT NULL DEFAULT false,
    ADD COLUMN parent_id text;

ALTER TABLE field_options
    ADD CONSTRAINT field_options_parent_id_check CHECK (
        parent_id IS NULL OR (parent_id ~ '^[A-Za-z0-9_.-]{1,128}$' AND parent_id <> id)
    ) NOT VALID;

ALTER TABLE field_options
    VALIDATE CONSTRAINT field_options_parent_id_check;

ALTER TABLE field_defs
    ADD COLUMN number_format jsonb;

ALTER TABLE field_defs
    ADD CONSTRAINT field_defs_number_format_check CHECK (
        CASE
            WHEN number_format IS NULL THEN true
            ELSE kind IN ('number', 'formula') AND jsonb_typeof(number_format) = 'object'
        END
    ) NOT VALID;

ALTER TABLE field_defs
    VALIDATE CONSTRAINT field_defs_number_format_check;
