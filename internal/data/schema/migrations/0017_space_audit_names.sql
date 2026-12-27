-- aster:phase=expand
-- Capture the resource name at event time when one is available.
ALTER TABLE space_audit_events ADD COLUMN resource_name text
    CONSTRAINT space_audit_events_resource_name_check CHECK (resource_name <> '');
