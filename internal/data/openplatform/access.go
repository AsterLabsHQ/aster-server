package openplatform

import (
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
)

const crossSpaceLinkEventTypesSQL = outbox.CrossSpaceLinkEventTypesSQL

// Link and unlink have identical access requirements. The edge itself can
// be absent. Both records and the definition still constrain the audience.
const linkAccessSQL = `EXISTS (
    SELECT 1 FROM relation_defs rel
    JOIN (` + authzsql.PublicItems + `) src ON (src.tenant_id,src.project_id,src.type_id,src.id)=
        (rel.tenant_id,rel.project_id,rel.source_type_id,parse_work_item_uuid(o.customer_payload #>> '{data,sourceId}'))
    JOIN (` + authzsql.PublicItems + `) dst ON (dst.tenant_id,dst.project_id,dst.type_id,dst.id)=
        (rel.tenant_id,rel.project_id,rel.target_type_id,parse_work_item_uuid(o.customer_payload #>> '{data,targetId}'))
    WHERE (rel.tenant_id,rel.project_id,rel.id)=(o.tenant_id,o.project_id,o.customer_payload #>> '{data,relationId}')
      AND src.archived_at IS NULL AND src.deleted_at IS NULL AND dst.archived_at IS NULL AND dst.deleted_at IS NULL
      AND (rel.target_field_id IS NULL OR EXISTS (
          SELECT 1 FROM field_defs f
          WHERE (f.tenant_id,f.project_id,f.type_id,f.id)=(dst.tenant_id,dst.project_id,dst.type_id,rel.target_field_id)
            AND project_public_field_allows(f.read_role_ids,f.read_group_ids))))`

// Both authorization IDs must be the ones captured for this installation
// when the producer held the locks on the two projects.
const crossSpaceGrantSQL = `o.cross_space_authorizations_captured AND EXISTS (
    SELECT 1 FROM cross_space_event_authorizations captured
    JOIN application_installations i ON (i.tenant_id,i.id)=(o.tenant_id,captured.installation_id)
    JOIN application_project_grants a ON (a.tenant_id,a.installation_id,a.project_id,a.authorization_id)=
        (i.tenant_id,i.id,o.customer_payload #>> '{data,sourceProjectId}',captured.source_authorization_id)
    JOIN application_project_grants b ON (b.tenant_id,b.installation_id,b.project_id,b.authorization_id)=
        (i.tenant_id,i.id,o.customer_payload #>> '{data,targetProjectId}',captured.target_authorization_id)
    WHERE captured.event_id=o.event_id AND i.revoked_at IS NULL AND 'events:read'=ANY(i.authorized_scopes)
      AND captured.installation_id=s.installation_id)`

const crossSpaceAccessSQL = `EXISTS (
    SELECT 1 FROM cross_space_relations rel
    JOIN active_projects a ON (a.tenant_id,a.space_id,a.id)=(rel.tenant_id,rel.source_space_id,rel.source_project_id)
    JOIN active_projects b ON (b.tenant_id,b.space_id,b.id)=(rel.tenant_id,rel.target_space_id,rel.target_project_id)
    JOIN (` + authzsql.PublicItems + `) src ON (src.tenant_id,src.project_id,src.type_id,src.id)=
        (a.tenant_id,a.id,rel.source_type_id,parse_work_item_uuid(o.customer_payload #>> '{data,sourceRecordId}'))
    JOIN (` + authzsql.PublicItems + `) dst ON (dst.tenant_id,dst.project_id,dst.type_id,dst.id)=
        (b.tenant_id,b.id,rel.target_type_id,parse_work_item_uuid(o.customer_payload #>> '{data,targetRecordId}'))
    WHERE (rel.tenant_id,rel.id,rel.state)=(o.tenant_id,o.customer_payload #>> '{data,relationId}','active')
      AND (a.id,b.id)=(o.customer_payload #>> '{data,sourceProjectId}',o.customer_payload #>> '{data,targetProjectId}')
      AND o.project_id IN (a.id,b.id)
      AND src.archived_at IS NULL AND src.deleted_at IS NULL AND dst.archived_at IS NULL AND dst.deleted_at IS NULL
      AND (cardinality(rel.source_workflow_ids)=0 OR src.flow_key=ANY(rel.source_workflow_ids))
      AND (cardinality(rel.target_workflow_ids)=0 OR dst.flow_key=ANY(rel.target_workflow_ids)))`

// The configuration revision and completion counts are occurrence facts.
// Only the imported type's current public policy affects the summary.
const importAccessSQL = `EXISTS (
    SELECT 1 FROM entity_types k WHERE (k.tenant_id,k.project_id,k.id)=
        (o.tenant_id,o.project_id,o.customer_payload #>> '{data,typeId}')
    AND project_public_record_type_allows(k.visibility,k.read_group_ids))`

// o is the outbox row and s supplies the authorized installation. Only
// work-item snapshots have references which may need individual removal.
const wholeSnapshotSQL = `jsonb_build_object('snapshot',o.customer_payload)`

const subscriptionAccessSQL = `CASE WHEN o.customer_visible AND ` + outbox.SnapshotMatchesSQL + `
    AND project_scope_is_active(o.tenant_id,o.project_id) THEN CASE
    WHEN o.customer_payload #>> '{resource,type}'='work_item' THEN ` + authzsql.RecordAccess + `
    WHEN o.event_type='project.config_published' THEN ` + wholeSnapshotSQL + `
    WHEN o.event_type='work_item.import_completed' AND ` + importAccessSQL + ` THEN ` + wholeSnapshotSQL + `
    WHEN o.event_type IN ('work_item.linked','work_item.unlinked') AND ` + linkAccessSQL + ` THEN ` + wholeSnapshotSQL + `
    WHEN o.event_type IN ` + crossSpaceLinkEventTypesSQL + ` AND ` + crossSpaceAccessSQL + ` AND ` + crossSpaceGrantSQL + `
        THEN ` + wholeSnapshotSQL + ` END END`

// The queued copy identifies the immutable source. Always authorize the
// original row, including when inspecting history or replaying a delivery.
const webhookDeliveryCustomerPayloadSQL = `(SELECT ` + subscriptionAccessSQL + `
    FROM event_outbox o
    WHERE (o.tenant_id,o.project_id,o.event_id,o.position,o.event_type)=
        (d.tenant_id,s.project_id,d.event_id,d.outbox_position,d.event_type)
      AND d.payload=o.customer_payload)`
