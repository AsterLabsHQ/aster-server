ALTER TABLE field_defs ADD COLUMN help_links jsonb;

ALTER TABLE field_defs ADD CONSTRAINT field_defs_help_links_check CHECK (
    CASE
        WHEN help_links IS NULL THEN true
        WHEN jsonb_typeof(help_links) = 'array' THEN
            jsonb_array_length(help_links) BETWEEN 1 AND 8
            AND jsonb_array_length(help_links) = jsonb_array_length(jsonb_path_query_array(help_links,
                'strict $[*] ? (@.type() == "object" && @.label.type() == "string" && @.url.type() == "string"
                    && @.label != "" && @.url != "")'))
        ELSE false
    END
);
