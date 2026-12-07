package store

import (
	"fmt"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/crossspacekit"
)

type RecordLinkEndpoint = crossspacekit.RecordLinkEndpoint

const (
	recordLinkOutbound = "outbound"
	recordLinkInbound  = "inbound"
)

// Both endpoints must be active. The caller separately checks the anchor's
// access in the same snapshot, and the counterpart uses alias r in either direction.
func recordLinkReadFrom(sourceAlias, targetAlias, anchorColumn string) string {
	return parameterizedRecordLinkReadFrom(sourceAlias, targetAlias, anchorColumn,
		recordLinkReadParameters{tenant: "$1", project: "$2", member: "$3", admin: "$4", anchor: "$5"})
}

type recordLinkReadParameters struct {
	tenant, project, member, admin, anchor string
	peerTable, linkTable                   string
}

func parameterizedRecordLinkReadFrom(sourceAlias, targetAlias, anchorColumn string, params recordLinkReadParameters) string {
	sourceTable, targetTable := "records", "records"
	if params.peerTable != "" {
		if sourceAlias == "r" {
			sourceTable = params.peerTable
		} else {
			targetTable = params.peerTable
		}
	}
	linkTable := params.linkTable
	if linkTable == "" {
		linkTable = "record_links"
	}
	return fmt.Sprintf(` FROM %[11]s l
		JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
		JOIN %[9]s %[1]s ON (%[1]s.tenant_id, %[1]s.project_id, %[1]s.type_id, %[1]s.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
		JOIN %[10]s %[2]s ON (%[2]s.tenant_id, %[2]s.project_id, %[2]s.type_id, %[2]s.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
		WHERE l.tenant_id = %[6]s AND l.project_id = %[7]s AND l.%[3]s = %[8]s AND anchor.archived_at IS NULL AND r.archived_at IS NULL
		AND %[4]s
		AND %[5]s`, sourceAlias, targetAlias, anchorColumn, authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref(params.member), authzsql.Ref(params.admin), authzsql.NotDeleted),
		recordLinkSelectorReadableSQL("definition", targetAlias, params.member, params.admin), params.tenant, params.project, params.anchor,
		sourceTable, targetTable, linkTable)
}

func recordLinkSelectorReadableSQL(definitionAlias, targetAlias, memberExpression, adminExpression string) string {
	return fmt.Sprintf(`(%[1]s.target_field_id IS NULL OR %[3]s::boolean OR EXISTS (
		SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
			(%[2]s.tenant_id, %[2]s.project_id, %[2]s.type_id, %[1]s.target_field_id)
		AND %[4]s))`, definitionAlias, targetAlias, adminExpression,
		authzsql.FieldReadable(authzsql.Table(targetAlias), authzsql.Table("selector"), authzsql.Ref(memberExpression), authzsql.Ref(adminExpression)))
}
