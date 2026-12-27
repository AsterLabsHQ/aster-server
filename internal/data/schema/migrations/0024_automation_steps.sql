-- aster:phase=expand
-- Per-step execution receipts for automation runs.
ALTER TABLE automation_runs
	ADD COLUMN steps jsonb,
	ADD CONSTRAINT automation_runs_steps_check
		CHECK (steps IS NULL OR (
			jsonb_typeof(steps) = 'array'
			AND jsonb_array_length(steps) BETWEEN 1 AND 10
		));
