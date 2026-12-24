-- aster:phase=expand
-- The activity that holds the current plan of a run, so that lists of runs do
-- not search the activities for it.
ALTER TABLE agent_runs ADD COLUMN plan_seq bigint
    CONSTRAINT agent_runs_plan_seq_check CHECK (plan_seq > 0);
