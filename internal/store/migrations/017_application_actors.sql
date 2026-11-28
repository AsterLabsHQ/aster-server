ALTER TABLE audit_events
    ALTER COLUMN actor_member_id DROP NOT NULL,
    ADD COLUMN actor_application_id text,
    ADD COLUMN actor_installation_id text,
    ADD CONSTRAINT audit_events_actor_identity CHECK (
        (actor_member_id IS NOT NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL)
        OR (actor_member_id IS NULL AND actor_application_id IS NOT NULL AND actor_installation_id IS NOT NULL)
    ),
    ADD CONSTRAINT audit_events_application_actor_fk
        FOREIGN KEY (tenant_id, actor_installation_id, actor_application_id)
        REFERENCES application_installations (tenant_id, id, application_id);

ALTER TABLE idempotency_keys
    DROP CONSTRAINT idempotency_keys_pkey,
    ALTER COLUMN member_id DROP NOT NULL,
    ADD COLUMN installation_id text,
    ADD CONSTRAINT idempotency_keys_actor_identity CHECK ((member_id IS NULL) <> (installation_id IS NULL)),
    ADD CONSTRAINT idempotency_keys_installation_fk FOREIGN KEY (tenant_id, installation_id)
        REFERENCES application_installations (tenant_id, id);

CREATE UNIQUE INDEX idempotency_keys_members
    ON idempotency_keys (tenant_id, project_id, member_id, operation, key) WHERE member_id IS NOT NULL;

CREATE UNIQUE INDEX idempotency_keys_installations
    ON idempotency_keys (tenant_id, project_id, installation_id, operation, key) WHERE installation_id IS NOT NULL;
