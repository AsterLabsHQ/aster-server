ALTER TABLE event_projection_quarantine DROP CONSTRAINT event_projection_quarantine_reason_check;
ALTER TABLE event_projection_quarantine ADD CONSTRAINT event_projection_quarantine_reason_check
    CHECK (reason IN ('invalid_envelope', 'invalid_key', 'identity_conflict', 'outside_history'));
