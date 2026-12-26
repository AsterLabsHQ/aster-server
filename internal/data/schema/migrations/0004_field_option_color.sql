-- aster:phase=expand
-- A named color of a select option. NULL means no color was chosen.
ALTER TABLE field_options ADD COLUMN color text
    CONSTRAINT field_options_color_check CHECK (color ~ '^[a-z]{1,16}$');
