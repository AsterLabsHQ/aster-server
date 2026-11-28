ALTER TABLE project_views ADD COLUMN created_at timestamptz, ADD COLUMN updated_at timestamptz;
ALTER TABLE panorama_views ADD COLUMN created_at timestamptz, ADD COLUMN updated_at timestamptz;
ALTER TABLE panorama_metric_charts ADD COLUMN created_at timestamptz, ADD COLUMN updated_at timestamptz;

-- Private views and initial template-materialized views lack creation events.
-- Leave missing or ambiguous dates null, and do not infer an edit time from creation.
WITH known_creations AS (
    SELECT view.tenant_id, view.project_id, view.id, min(audit.occurred_at) AS occurred_at
    FROM project_views view
    JOIN audit_events audit ON (audit.tenant_id, audit.project_id, audit.resource_type, audit.resource_id) =
        (view.tenant_id, view.project_id, 'project_view', view.id)
    WHERE view.visibility = 'shared' AND audit.event_type = 'project.view_created' AND audit.resource_revision = 1
      AND audit.actor_member_id = view.created_by AND audit.details->'viewId' = to_jsonb(view.id)
    GROUP BY view.tenant_id, view.project_id, view.id HAVING count(*) = 1
)
UPDATE project_views view SET created_at = known.occurred_at
FROM known_creations known WHERE (view.tenant_id, view.project_id, view.id) = (known.tenant_id, known.project_id, known.id);

WITH known_creations AS (
    SELECT view.tenant_id, view.id, min(audit.occurred_at) AS occurred_at
    FROM panorama_views view
    JOIN space_config_audit_events audit ON (audit.tenant_id, audit.space_id, audit.resource_type, audit.resource_id) =
        (view.tenant_id, view.space_id, 'panorama_view', view.id)
    WHERE view.visibility = 'shared' AND audit.event_type = 'space.panorama_view_created' AND audit.resource_revision = 1
      AND audit.actor_member_id = view.created_by AND audit.details->'viewId' = to_jsonb(view.id)
      AND audit.details->'revision' = '1'::jsonb
    GROUP BY view.tenant_id, view.id HAVING count(*) = 1
)
UPDATE panorama_views view SET created_at = known.occurred_at
FROM known_creations known WHERE (view.tenant_id, view.id) = (known.tenant_id, known.id);

-- A chart ID is local to its panorama. The chart resource and its typed space
-- scope are insufficient without the exact panorama ID from the event details.
WITH known_creations AS (
    SELECT chart.tenant_id, chart.view_id, chart.id, min(audit.occurred_at) AS occurred_at
    FROM panorama_metric_charts chart
    JOIN panorama_views view ON (view.tenant_id, view.id) = (chart.tenant_id, chart.view_id)
    JOIN space_config_audit_events audit ON (audit.tenant_id, audit.space_id, audit.resource_type, audit.resource_id) =
        (chart.tenant_id, view.space_id, 'panorama_metric_chart', chart.id)
    WHERE view.visibility = 'shared' AND audit.event_type = 'space.panorama_metric_chart_created' AND audit.resource_revision = 1
      AND audit.details->'viewId' = to_jsonb(chart.view_id) AND audit.details->'chartId' = to_jsonb(chart.id)
      AND audit.details->'revision' = '1'::jsonb
    GROUP BY chart.tenant_id, chart.view_id, chart.id HAVING count(*) = 1
)
UPDATE panorama_metric_charts chart SET created_at = known.occurred_at
FROM known_creations known WHERE (chart.tenant_id, chart.view_id, chart.id) = (known.tenant_id, known.view_id, known.id);

ALTER TABLE project_views
    ALTER COLUMN created_at SET DEFAULT statement_timestamp(),
    ALTER COLUMN updated_at SET DEFAULT statement_timestamp(),
    ADD CONSTRAINT project_view_timestamp_order CHECK (updated_at >= created_at);
ALTER TABLE panorama_views
    ALTER COLUMN created_at SET DEFAULT statement_timestamp(),
    ALTER COLUMN updated_at SET DEFAULT statement_timestamp(),
    ADD CONSTRAINT panorama_view_timestamp_order CHECK (updated_at >= created_at);
ALTER TABLE panorama_metric_charts
    ALTER COLUMN created_at SET DEFAULT statement_timestamp(),
    ALTER COLUMN updated_at SET DEFAULT statement_timestamp(),
    ADD CONSTRAINT panorama_metric_chart_timestamp_order CHECK (updated_at >= created_at);

CREATE TRIGGER project_views_touch_updated_at BEFORE UPDATE OF revision ON project_views FOR EACH ROW
WHEN (OLD.revision IS DISTINCT FROM NEW.revision)
EXECUTE FUNCTION set_core_entity_updated_at();
CREATE TRIGGER panorama_views_touch_updated_at BEFORE UPDATE OF revision ON panorama_views FOR EACH ROW
WHEN (OLD.revision IS DISTINCT FROM NEW.revision)
EXECUTE FUNCTION set_core_entity_updated_at();
CREATE TRIGGER panorama_metric_charts_touch_updated_at BEFORE UPDATE OF revision ON panorama_metric_charts FOR EACH ROW
WHEN (OLD.revision IS DISTINCT FROM NEW.revision)
EXECUTE FUNCTION set_core_entity_updated_at();

ALTER TABLE project_templates ADD COLUMN updated_at timestamptz;
ALTER TABLE project_template_drafts ADD COLUMN updated_at timestamptz;

-- A root represents the current release pointer. Original creation is its only
-- known transition until a release is selected. Draft writes have their own clock.
UPDATE project_templates root SET updated_at = GREATEST(root.created_at, (
    SELECT release.published_at FROM project_template_revisions release
    WHERE (release.tenant_id, release.template_id, release.scope_space_id, release.revision) =
        (root.tenant_id, root.id, root.scope_space_id, root.current_revision)
));

-- Publication time cannot establish when a draft was last saved. Some historical
-- commands explicitly recorded the exact current draft revision and its write.
WITH known_writes AS (
    SELECT draft.tenant_id, draft.template_id, min(audit.occurred_at) AS occurred_at
    FROM project_template_drafts draft
    JOIN space_config_audit_events audit ON (audit.tenant_id, audit.space_id, audit.resource_id, audit.resource_revision) =
        (draft.tenant_id, draft.space_id, draft.template_id, draft.draft_revision)
    WHERE audit.details->'templateId' = to_jsonb(draft.template_id)
      AND audit.details->'draftRevision' = to_jsonb(draft.draft_revision)
      AND ((audit.event_type, audit.resource_type) = ('space.project_template_components_imported', 'project_template_draft')
           OR ((audit.event_type, audit.resource_type) = ('space.project_template_draft_derived', 'project_template')
               AND draft.draft_revision = 1))
    GROUP BY draft.tenant_id, draft.template_id HAVING count(*) = 1
)
UPDATE project_template_drafts draft SET updated_at = known.occurred_at
FROM known_writes known WHERE (draft.tenant_id, draft.template_id) = (known.tenant_id, known.template_id);

ALTER TABLE project_templates
    ALTER COLUMN updated_at SET DEFAULT CURRENT_TIMESTAMP,
    ALTER COLUMN updated_at SET NOT NULL,
    ADD CONSTRAINT project_template_timestamp_order CHECK (updated_at >= created_at);
ALTER TABLE project_template_drafts ALTER COLUMN updated_at SET DEFAULT statement_timestamp();

CREATE TRIGGER project_templates_touch_updated_at BEFORE UPDATE OF current_revision ON project_templates FOR EACH ROW
WHEN (OLD.current_revision IS DISTINCT FROM NEW.current_revision)
EXECUTE FUNCTION set_core_entity_updated_at();

CREATE FUNCTION set_project_template_draft_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at);
    RETURN NEW;
END;
$$;

CREATE TRIGGER project_template_drafts_touch_updated_at BEFORE UPDATE OF draft_revision ON project_template_drafts FOR EACH ROW
WHEN (OLD.draft_revision IS DISTINCT FROM NEW.draft_revision)
EXECUTE FUNCTION set_project_template_draft_updated_at();
