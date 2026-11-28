CREATE TABLE local_bootstrap_identity (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id)
);

INSERT INTO local_bootstrap_identity (tenant_id, member_id)
SELECT tenant_id, id FROM tenant_members
WHERE (tenant_id, id, user_id) = ('ones-local', 'local-admin', 'ones-local-admin');
