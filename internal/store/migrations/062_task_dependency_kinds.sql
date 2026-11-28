ALTER TABLE task_dependencies
    ADD COLUMN kind text NOT NULL DEFAULT 'finish_to_start'
    CONSTRAINT task_dependencies_kind_check CHECK (kind IN ('finish_to_start', 'finish_to_finish'));
