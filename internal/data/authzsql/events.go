package authzsql

// PublicItemAudience is the public audience of item joined to its current
// kind. A matching restriction requires a member, which applications lack.
const PublicItemAudience = `(project_public_record_type_allows(kind.visibility,kind.read_group_ids)
    AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(kind.visibility_rules) AS public_rule(rule)
        WHERE project_record_visibility_rule_matches(item.attributes,public_rule.rule)))`

// PublicItems is used only under tenant, project and record ID predicates.
const PublicItems = `SELECT item.tenant_id,item.project_id,item.id,item.type_id,item.flow_key,item.flow_config_revision,
        item.deleted_at,item.archived_at
    FROM records item JOIN entity_types kind
      ON (kind.tenant_id,kind.project_id,kind.id)=(item.tenant_id,item.project_id,item.type_id)
    WHERE ` + PublicItemAudience

// Both pins are resolved against the source's current type. Reusing a flow
// and node ID after retyping does not prove the node existed at the origin.
const publicOrigin = ` AND EXISTS (
    SELECT 1 FROM jsonb_array_elements(origin.snapshot #> '{nodeFlow,nodes}') AS original(n)
    WHERE original.n->>'id'=b.source_node_id AND original.n->'restricted' IS DISTINCT FROM 'true'::jsonb)`

const reviewAccess = `EXISTS (
    SELECT 1 FROM (` + PublicItems + `) child
    JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.type_id,flow.flow_key,flow.config_revision)=
        (item.tenant_id,item.project_id,item.type_id,item.flow_key,item.flow_config_revision)
    WHERE (child.tenant_id,child.project_id,child.id)=(item.tenant_id,item.project_id,
        parse_work_item_uuid(CASE WHEN o.event_type='work_item.review_issue_raised'
            THEN o.customer_payload #>> '{data,issueRecordId}' ELSE o.customer_payload #>> '{data,deliverableId}' END))
      AND (o.event_type='work_item.review_element_trimmed' OR child.deleted_at IS NULL)
      AND item.flow_key=o.customer_payload #>> '{data,workflowId}'
      AND EXISTS (SELECT 1 FROM jsonb_array_elements(flow.snapshot #> '{nodeFlow,nodes}') AS node(n)
          WHERE n->>'id'=o.customer_payload #>> '{data,nodeId}' AND n->'restricted' IS DISTINCT FROM 'true'::jsonb)
      AND CASE WHEN o.event_type='work_item.review_issue_raised' THEN EXISTS (
          SELECT 1 FROM record_review_issues b
          JOIN project_record_flows origin ON (origin.tenant_id,origin.project_id,origin.type_id,origin.flow_key,origin.config_revision)=
              (b.tenant_id,b.project_id,item.type_id,b.source_workflow_id,b.source_flow_config_revision)
          WHERE (b.tenant_id,b.project_id,b.source_record_id,b.issue_record_id,b.source_workflow_id,b.source_node_id)=
              (item.tenant_id,item.project_id,item.id,child.id,item.flow_key,o.customer_payload #>> '{data,nodeId}')
          ` + publicOrigin + `)
      ELSE EXISTS (
          SELECT 1 FROM record_plan_generated_deliverables b
          JOIN project_record_flows origin ON (origin.tenant_id,origin.project_id,origin.type_id,origin.flow_key,origin.config_revision)=
              (b.tenant_id,b.project_id,item.type_id,b.source_workflow_id,b.source_config_revision)
          WHERE (b.tenant_id,b.project_id,b.source_id,b.deliverable_id,b.source_workflow_id,b.source_node_id)=
              (item.tenant_id,item.project_id,item.id,child.id,item.flow_key,o.customer_payload #>> '{data,nodeId}')
          AND b.element_key<>'' ` + publicOrigin + `) END)`

// RecordAccess returns the stored snapshot plus current permissions. Visibility
// must be decided before LIMIT, cursor expiry, queue claims and replay. Go
// intersects the permission sets with the already sealed data in event order.
const RecordAccess = `(SELECT jsonb_build_object('snapshot',o.customer_payload,
        'owner',o.event_type='work_item.created' AND EXISTS (
            SELECT 1 FROM (` + PublicItems + `) owner
            WHERE (owner.tenant_id,owner.project_id,owner.id)=
                (item.tenant_id,item.project_id,parse_work_item_uuid(o.customer_payload #>> '{data,ownerId}'))
              AND owner.deleted_at IS NULL),
        'fields',fields.ids,
        'previous',prior.id IS NOT NULL,
        'dropped',CASE WHEN prior.id IS NOT NULL THEN ARRAY(
            SELECT f.id FROM field_defs f
            WHERE (f.tenant_id,f.project_id,f.type_id)=(prior.tenant_id,prior.project_id,prior.id)
              AND (o.customer_payload #> '{data,droppedFieldIds}') ? f.id
              AND project_public_field_allows(f.read_role_ids,f.read_group_ids)) END)
    FROM (` + PublicItems + `) item
    LEFT JOIN entity_types prior ON o.event_type='work_item.type_changed'
        AND (prior.tenant_id,prior.project_id,prior.id)=(item.tenant_id,item.project_id,o.customer_payload #>> '{data,previousTypeId}')
        AND project_public_record_type_allows(prior.visibility,prior.read_group_ids) AND prior.visibility_rules='[]'::jsonb
    CROSS JOIN LATERAL (SELECT array_agg(f.id) AS ids FROM field_defs f
        WHERE o.event_type IN ('work_item.updated','work_item.type_changed')
          AND (f.tenant_id,f.project_id,f.type_id)=(item.tenant_id,item.project_id,item.type_id)
          AND (o.customer_payload #> '{data,fieldIds}') ? f.id
          AND project_public_field_allows(f.read_role_ids,f.read_group_ids)) fields
    WHERE (item.tenant_id,item.project_id,item.id)=
        (o.tenant_id,o.project_id,parse_work_item_uuid(o.customer_payload #>> '{resource,id}'))
      AND (o.event_type='work_item.deleted' OR item.deleted_at IS NULL)
      AND (o.event_type<>'work_item.updated' OR o.customer_payload #> '{data,titleChanged}'='true'::jsonb OR fields.ids IS NOT NULL)
      AND (o.event_type NOT IN ('work_item.review_element_trimmed','work_item.review_element_added','work_item.review_issue_raised')
           OR ` + reviewAccess + `))`
