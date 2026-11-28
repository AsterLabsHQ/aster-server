-- Earlier schemas did not record when a membership was created.
ALTER TABLE tenant_members ADD COLUMN created_at timestamptz;
ALTER TABLE tenant_members ALTER COLUMN created_at SET DEFAULT clock_timestamp();
