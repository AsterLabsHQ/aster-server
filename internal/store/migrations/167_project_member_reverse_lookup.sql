-- Member project listings and deactivation checks start from the member within a tenant.
CREATE INDEX project_members_by_member ON project_members (tenant_id, member_id, project_id);
