-- aster:phase=expand
-- Revoking assignment must not invalidate existing rules or event subscriptions.
ALTER TABLE application_project_grants
    ADD COLUMN automation_assign boolean NOT NULL DEFAULT false,
    ADD COLUMN assignment_generation bigint NOT NULL DEFAULT 0,
    ADD CONSTRAINT application_project_grants_assignment_check CHECK (
        assignment_generation >= 0 AND (NOT automation_assign OR (role = 'editor' AND assignment_generation > 0))
    );

ALTER TABLE automation_rule_revisions
    ADD COLUMN assignment_generation bigint NOT NULL DEFAULT 0,
    ADD CONSTRAINT automation_rule_revisions_assignment_check CHECK (
        assignment_generation >= 0
        AND (assignment_generation > 0) = (actions @> '[{"kind":"set_assignees"}]'::jsonb)
    );
