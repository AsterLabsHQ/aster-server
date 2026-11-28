ALTER TABLE project_templates
    ADD COLUMN space_authored boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT project_template_space_authored_scope CHECK (NOT space_authored OR space_id IS NOT NULL);
