ALTER TABLE tasks ALTER COLUMN owner_id DROP NOT NULL;

ALTER TABLE task_assignees DROP CONSTRAINT task_assignees_tenant_id_project_id_task_id_fkey;
ALTER TABLE task_assignees RENAME TO record_assignees;
ALTER TABLE record_assignees RENAME COLUMN task_id TO record_id;
ALTER TABLE record_assignees ADD FOREIGN KEY (tenant_id, project_id, record_id)
    REFERENCES records (tenant_id, project_id, id);
ALTER INDEX task_assignees_by_member RENAME TO record_assignees_by_member;
