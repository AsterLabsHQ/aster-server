ALTER TABLE space_business_lines
    ADD COLUMN routing_key text CHECK (routing_key ~ '^[A-Za-z0-9_.-]{1,128}$');
