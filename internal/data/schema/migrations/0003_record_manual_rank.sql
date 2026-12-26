-- aster:phase=expand
-- The saved order of a project's work items. NULL means the item was never
-- moved and is ordered by its identifier, which starts with its creation time.
ALTER TABLE records ADD COLUMN manual_rank text COLLATE "C"
    CONSTRAINT records_manual_rank_check CHECK (manual_rank ~ '^[-0-9a-z]{0,127}[0-9a-z]$');
