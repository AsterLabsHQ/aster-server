ALTER TABLE field_defs DROP CONSTRAINT field_defs_kind_check;
ALTER TABLE field_defs ADD CONSTRAINT field_defs_kind_check
    CHECK (kind IN ('text', 'number', 'select', 'boolean', 'multi_select', 'date', 'date_range',
        'percentage', 'url', 'member', 'multi_member', 'rich_text', 'tags'));
