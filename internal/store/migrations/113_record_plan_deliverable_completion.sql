ALTER TABLE record_plan_generated_deliverables
    ADD COLUMN requires_completion boolean NOT NULL DEFAULT false;
