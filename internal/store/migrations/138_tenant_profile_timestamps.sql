ALTER TABLE tenants
    ADD COLUMN slug text UNIQUE CHECK (slug ~ '^[a-z][a-z0-9-]{0,62}$'),
    ADD COLUMN created_at timestamptz,
    ADD COLUMN updated_at timestamptz,
    ADD CONSTRAINT tenants_timestamp_order CHECK (updated_at >= created_at);

-- The original creation time was never recorded. Only recover known slugs.
UPDATE tenants SET slug = 'ones-local' WHERE id = 'ones-local';
UPDATE tenants SET slug = 'demo' WHERE id = 'demo';

ALTER TABLE tenants
    ALTER COLUMN created_at SET DEFAULT CURRENT_TIMESTAMP,
    ALTER COLUMN updated_at SET DEFAULT CURRENT_TIMESTAMP;

CREATE FUNCTION set_tenant_profile_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at, OLD.created_at);
    RETURN NEW;
END;
$$;

CREATE TRIGGER tenants_update_profile_timestamp
BEFORE UPDATE OF name, slug ON tenants FOR EACH ROW
WHEN ((OLD.name, OLD.slug) IS DISTINCT FROM (NEW.name, NEW.slug))
EXECUTE FUNCTION set_tenant_profile_updated_at();
