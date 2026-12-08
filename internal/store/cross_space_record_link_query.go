package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"ones.local/backend/internal/authzsql"

	"ones.local/backend/internal/crossspacekit"
)

type CrossSpaceLinkQueryInput = crossspacekit.CrossSpaceLinkQueryInput
type CrossSpaceCandidateQueryInput = crossspacekit.CrossSpaceCandidateQueryInput
type CrossSpaceLinkPage = crossspacekit.CrossSpaceLinkPage

type CrossSpaceCandidatePage = crossspacekit.CrossSpaceCandidatePage

func crossSpaceCursorScope(actor Principal, projectID, recordID, relationID, search string, revisions ...string) string {
	data, _ := json.Marshal(append([]string{"cross_space_record_links", actor.TenantID, actor.MemberID,
		actor.AppID, actor.InstallationID, projectID, recordID, relationID, search}, revisions...))
	return recordQueryChecksum(data)
}

func encodeCrossSpaceCursor(scope, projectID, id string) string {
	return crossspacekit.EncodeCursor(scope, projectID, id)
}

type crossSpaceLinkReadAnchor struct {
	crossSpaceLinkRecord
	access         recordAccess
	configRevision int64
}

func readCrossSpaceLinkAnchor(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID string) (crossSpaceLinkRecord, error) {
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, projectID, recordID)
	return anchor.crossSpaceLinkRecord, err
}

func readCrossSpaceLinkAnchorAccess(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID string) (crossSpaceLinkReadAnchor, error) {
	if automationExecutionForActor(ctx, actor) != nil {
		return crossSpaceLinkReadAnchor{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(projectID) || !ValidWorkItemID(recordID) {
		return crossSpaceLinkReadAnchor{}, invalid("invalid_cross_space_link", "跨空间关联或工作项标识无效")
	}
	revision, admin, err := projectRecordReadAccess(ctx, tx, actor, projectID)
	if err != nil {
		return crossSpaceLinkReadAnchor{}, err
	}
	access := recordAccess{tx: tx, actor: actor, projectID: projectID, admin: admin}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return crossSpaceLinkReadAnchor{}, err
	}
	record, err := loadCrossSpaceLinkRecord(ctx, tx, actor.TenantID, projectID, recordID)
	return crossSpaceLinkReadAnchor{crossSpaceLinkRecord: record, access: access, configRevision: revision}, err
}

func crossSpaceAccessibleProjects(actor Principal) (string, string, string) {
	if actor.IsApplication() {
		return `accessible_projects AS NOT MATERIALIZED (
			SELECT p.id, p.name, p.space_id, p.current_config_revision, false AS admin, g.role = 'editor' AS editor
			FROM active_projects p JOIN application_project_grants g ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
			WHERE p.tenant_id = $1 AND g.installation_id = $2 AND p.current_config_revision IS NOT NULL)`, actor.InstallationID, "''"
	}
	return `accessible_projects AS NOT MATERIALIZED (
		SELECT p.id, p.name, p.space_id, p.current_config_revision, m.role = 'admin' AS admin, m.role IN ('admin', 'editor') AS editor
		FROM active_projects p JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND m.member_id = $2 AND p.current_config_revision IS NOT NULL)`, actor.MemberID, "$2"
}

type crossSpaceLinkSelection struct {
	relationID string
	direction  string
}

type crossSpaceLinkReadParameters struct {
	tenant, project, anchor, workflow, relation, direction string
	peerTable, linkTable                                   string
}

func parameterizedCrossSpaceLinkReadFrom(member string, params crossSpaceLinkReadParameters) string {
	peerTable := params.peerTable
	if peerTable == "" {
		peerTable = "records"
	}
	linkTable := params.linkTable
	if linkTable == "" {
		linkTable = "cross_space_record_links"
	}
	return fmt.Sprintf(` FROM %[9]s l
		JOIN cross_space_relations definition ON (definition.tenant_id, definition.id) = (l.tenant_id, l.relation_id)
		CROSS JOIN LATERAL (SELECT l.source_project_id = %[2]s AS outbound) opposite
		CROSS JOIN LATERAL (SELECT
			CASE WHEN opposite.outbound THEN l.target_project_id ELSE l.source_project_id END AS project_id,
			CASE WHEN opposite.outbound THEN l.target_type_id ELSE l.source_type_id END AS type_id,
			CASE WHEN opposite.outbound THEN l.target_record_id ELSE l.source_record_id END AS id
		) endpoint
		JOIN accessible_projects project ON project.id = endpoint.project_id
		JOIN %[8]s r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, project.id, endpoint.type_id, endpoint.id)
		WHERE l.tenant_id = %[1]s AND definition.state = 'active'
		AND ((l.source_project_id,l.source_record_id) = (%[2]s,%[3]s) OR (l.target_project_id,l.target_record_id) = (%[2]s,%[3]s))
		AND (%[5]s = '' OR l.relation_id = %[5]s)
		AND (%[6]s = '' OR opposite.outbound = (%[6]s = 'outbound'))
		AND r.archived_at IS NULL
		AND (cardinality(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END) = 0
			OR %[4]s = ANY(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END))
		AND (cardinality(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END) = 0
			OR r.flow_key = ANY(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END))
		AND %[7]s`, params.tenant, params.project, params.anchor, params.workflow,
		params.relation, params.direction, authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref(member), authzsql.Ref("project.admin"), authzsql.NotDeleted), peerTable, linkTable)
}
