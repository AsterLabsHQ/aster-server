ALTER TABLE task_dependencies
    ADD COLUMN schedule_linked boolean NOT NULL DEFAULT true;

ALTER TABLE record_plan_activity_dependencies
    ADD COLUMN schedule_linked boolean NOT NULL DEFAULT true;
