-- aster:phase=expand
-- The name that a resource had when the event happened. Older events have none.
ALTER TABLE space_audit_events ADD COLUMN resource_name text
    CONSTRAINT space_audit_events_resource_name_check CHECK (resource_name <> '');
