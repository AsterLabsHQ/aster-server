-- aster:phase=expand
-- Add condition match mode and multi-step actions to automation rule revisions,
-- and per-step execution receipts to automation runs.

ALTER TABLE automation_rule_revisions
	ADD COLUMN condition_match text NOT NULL DEFAULT 'all',
	ADD COLUMN actions jsonb;

ALTER TABLE automation_rule_revisions
	ADD CONSTRAINT automation_rule_revisions_condition_match_check
		CHECK (condition_match IN ('all', 'any')) NOT VALID,
	ADD CONSTRAINT automation_rule_revisions_actions_check
		CHECK ((actions IS NULL AND condition_match = 'all') OR (
			actions IS NOT NULL
			AND jsonb_typeof(actions) = 'array'
			AND jsonb_array_length(actions) BETWEEN 1 AND 10
			AND (trigger_event_type <> 'automation.recurring_scheduled' OR (
				jsonb_array_length(actions) = 1 AND condition_match = 'all' AND action = actions->0
			))
			AND (
				(jsonb_array_length(actions) = 1 AND condition_match = 'all' AND action = actions->0)
				OR action = '{"kind":"multi_step"}'::jsonb
			)
		)) NOT VALID;

ALTER TABLE automation_rule_revisions
	VALIDATE CONSTRAINT automation_rule_revisions_condition_match_check,
	VALIDATE CONSTRAINT automation_rule_revisions_actions_check;

ALTER TABLE automation_runs
	ADD COLUMN steps jsonb;

ALTER TABLE automation_runs
	ADD CONSTRAINT automation_runs_steps_check
		CHECK (steps IS NULL OR (
			jsonb_typeof(steps) = 'array'
			AND jsonb_array_length(steps) BETWEEN 1 AND 10
		)) NOT VALID;

ALTER TABLE automation_runs
	VALIDATE CONSTRAINT automation_runs_steps_check;
