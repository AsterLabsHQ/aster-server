ALTER TABLE records ADD COLUMN inactive_role_ids jsonb CHECK (
    inactive_role_ids IS NULL OR (
        jsonb_typeof(inactive_role_ids) = 'array'
        AND jsonb_array_length(inactive_role_ids) <= 80
        AND NOT jsonb_path_exists(inactive_role_ids, '$[*] ? (@.type() != "string")')
    )
);
