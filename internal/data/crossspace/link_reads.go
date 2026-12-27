package crossspace

import (
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"

	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func validRelatedViewSource(viewID, sourceID string) bool {
	return viewID == "" && sourceID == "" || crossspacemodel.ValidIdentifier(viewID) && crossspacemodel.ValidIdentifier(sourceID)
}

func (s *Service) readCrossSpaceLinkAnchorAccess(ctx context.Context, tx *sql.Tx, actor actor, projectID, recordID string, activeOnly bool) (crossspacemodel.LinkReadAnchor, error) {
	return s.collaborators.LinkRead.LoadAnchor(ctx, tx, actor, projectID, recordID, activeOnly)
}

func (s *Service) ListCrossSpaceRecordLinks(ctx context.Context, actor actor, projectID, recordID string, input crossspacebiz.CrossSpaceLinkQueryInput) (crossspacebiz.CrossSpaceLinkPage, error) {
	limit, err := crossSpacePageLimit(input.Limit)
	if err != nil {
		return crossspacebiz.CrossSpaceLinkPage{}, err
	}
	if !validRelatedViewSource(input.ViewID, input.SourceID) {
		return crossspacebiz.CrossSpaceLinkPage{}, invalid("invalid_view_id", "请选择有效的关联视图和来源")
	}
	scope := crossspacemodel.LinkCursorScope(actor, projectID, recordID, "", "")
	var position crossspacemodel.CursorPosition
	if input.ViewID == "" {
		position, err = crossspacemodel.DecodeCursor(input.Cursor, scope, false)
		if err != nil {
			return crossspacebiz.CrossSpaceLinkPage{}, err
		}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return crossspacebiz.CrossSpaceLinkPage{}, err
	}
	defer tx.Rollback()
	anchor, err := s.readCrossSpaceLinkAnchorAccess(ctx, tx, actor, projectID, recordID, actor.IsApplication())
	if err != nil {
		return crossspacebiz.CrossSpaceLinkPage{}, err
	}
	if input.ViewID != "" {
		page, err := s.readCrossSpaceRelatedViewPage(ctx, tx, actor, anchor, input, limit)
		if err != nil {
			return crossspacebiz.CrossSpaceLinkPage{}, err
		}
		return page, tx.Commit()
	}
	page := crossspacebiz.CrossSpaceLinkPage{}
	page.Items, err = s.crossSpaceLinkItems(ctx, tx, actor, anchor.LinkRecord, "", "", position.ID, limit+1, nil, nil)
	if err != nil {
		return crossspacebiz.CrossSpaceLinkPage{}, err
	}
	setCrossSpaceLinkContinuation(&page, scope, limit)
	page.Relations, err = crossSpaceLinkOptionsForAccess(ctx, tx, actor, anchor.LinkRecord, false)
	if err != nil {
		return crossspacebiz.CrossSpaceLinkPage{}, err
	}
	return page, tx.Commit()
}

func (s *Service) readCrossSpaceRelatedViewPage(ctx context.Context, tx *sql.Tx, actor actor, anchor crossspacemodel.LinkReadAnchor,
	input crossspacebiz.CrossSpaceLinkQueryInput, limit int) (crossspacebiz.CrossSpaceLinkPage, error) {
	view, err := s.collaborators.LinkRead.ResolveView(ctx, tx, actor, anchor, input.ViewID, input.SourceID)
	if err != nil {
		return crossspacebiz.CrossSpaceLinkPage{}, err
	}
	scope, err := view.ReadScope(ctx, "detail_view", "")
	if err != nil {
		return crossspacebiz.CrossSpaceLinkPage{}, err
	}
	position, err := crossspacemodel.DecodeCursor(input.Cursor, scope, false)
	if err != nil {
		return crossspacebiz.CrossSpaceLinkPage{}, err
	}
	page := crossspacebiz.CrossSpaceLinkPage{
		Items: []crossspacemodel.CrossSpaceRecordLink{}, Relations: []crossspacebiz.CrossSpaceRelation{}, ConfigRevision: anchor.ConfigRevision,
		SourceID: input.SourceID, ViewColumns: view.Columns,
	}
	if view.Direction == "" {
		return page, nil
	}
	page.Items, err = s.crossSpaceLinkItems(ctx, tx, actor, anchor.LinkRecord, view.Relation.ID, view.Direction, position.ID, limit+1, view.WorkflowIDs, view.Filter)
	if err != nil {
		return crossspacebiz.CrossSpaceLinkPage{}, err
	}
	setCrossSpaceLinkContinuation(&page, scope, limit)
	if err := view.ProjectLabels(ctx, page.Items); err != nil {
		return crossspacebiz.CrossSpaceLinkPage{}, err
	}
	return page, nil
}

func setCrossSpaceLinkContinuation(page *crossspacebiz.CrossSpaceLinkPage, scope string, limit int) {
	if len(page.Items) > limit {
		page.NextCursor = crossspacemodel.EncodeCursor(scope, "", page.Items[limit-1].ID)
		page.Items = page.Items[:limit]
	}
}

const crossSpaceLinkItemsSQL = ` SELECT
	l.id, l.relation_id, l.source_project_id, l.source_record_id, l.target_project_id, l.target_record_id,
	CASE WHEN opposite.outbound THEN 'outbound' ELSE 'inbound' END,
	r.id, r.type_id, r.title, r.status, r.revision, project.id, project.name, project.space_id
	FROM cross_space_record_links l
	JOIN cross_space_relations definition ON (definition.tenant_id, definition.id) = (l.tenant_id, l.relation_id)
	CROSS JOIN LATERAL (SELECT l.source_project_id = $3 AS outbound) opposite
	CROSS JOIN LATERAL (SELECT
		CASE WHEN opposite.outbound THEN l.target_project_id ELSE l.source_project_id END AS project_id,
		CASE WHEN opposite.outbound THEN l.target_type_id ELSE l.source_type_id END AS type_id,
		CASE WHEN opposite.outbound THEN l.target_record_id ELSE l.source_record_id END AS id
	) endpoint
	JOIN accessible_projects project ON project.id = endpoint.project_id
	JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, project.id, endpoint.type_id, endpoint.id)
	CROSS JOIN LATERAL (SELECT $12::jsonpath AS path, $13::jsonb AS predicates) filter_params
	WHERE l.tenant_id = $1 AND definition.state = 'active'
	AND ((l.source_project_id,l.source_record_id) = ($3,$4) OR (l.target_project_id,l.target_record_id) = ($3,$4))
	AND ($8 = '' OR l.relation_id = $8)
	AND ($9 = '' OR opposite.outbound = ($9 = 'outbound'))
	AND r.archived_at IS NULL
	AND (cardinality(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END) = 0
		OR $6 = ANY(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END))
	AND (cardinality(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END) = 0
		OR r.flow_key = ANY(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END))
	AND l.id COLLATE "C" > $5
	AND (COALESCE(cardinality($11::text[]),0) = 0 OR r.flow_key = ANY($11::text[]))
	AND `

func (s *Service) crossSpaceLinkItems(ctx context.Context, tx *sql.Tx, actor actor, anchor crossspacemodel.LinkRecord,
	relationID, direction, afterID string, limit int, workflows []string, filter *crossspacemodel.CrossSpaceRelatedViewFilter) ([]crossspacemodel.CrossSpaceRecordLink, error) {
	path, predicates, err := encodeRelatedFieldPredicate(filter, s.collaborators.LinkRead.FilterOperand)
	if err != nil {
		return nil, err
	}
	identity, member := actor.MemberID, actor.MemberID
	if actor.IsApplication() {
		identity, member = actor.InstallationID, ""
	}
	args := []any{actor.TenantID, identity, anchor.ProjectID, anchor.ID, afterID, anchor.FlowKey, limit, relationID, direction, member, workflows, path, predicates}
	remainder := crossSpaceLinkItemsSQL +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(10), authzsql.Ref("project.admin"), authzsql.NotDeleted) +
		` AND (filter_params.path IS NULL OR ` + relatedFieldPredicateStart +
		authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(10), authzsql.Ref("project.admin")) +
		relatedFieldPredicateCompare + `) ORDER BY l.id COLLATE "C" LIMIT $7`
	var rows *sql.Rows
	if actor.IsApplication() {
		rows, err = tx.QueryContext(ctx, `WITH `+crossSpaceApplicationProjectsSQL+remainder, args...)
	} else {
		rows, err = tx.QueryContext(ctx, `WITH `+crossSpaceMemberProjectsSQL+remainder, args...)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanCrossSpaceLinkItem)
}

func scanCrossSpaceLinkItem(row platformdb.RowScanner) (crossspacemodel.CrossSpaceRecordLink, error) {
	var link crossspacemodel.CrossSpaceRecordLink
	record := &link.Record
	err := row.Scan(&link.ID, &link.RelationID, &link.SourceProjectID, &link.SourceRecordID,
		&link.TargetProjectID, &link.TargetRecordID, &link.Direction,
		&record.ID, &record.TypeID, &record.Title, &record.Status, &record.Revision, &record.ProjectID, &record.ProjectName, &record.SpaceID)
	return link, err
}

const crossSpaceLinkOptionsSQL = ` SELECT ` + crossSpaceRelationColumns + `
	FROM cross_space_relations relation
	WHERE tenant_id = $1 AND state = 'active'
	AND ((source_space_id,source_project_id,source_type_id) = ($3,$8,$4) OR (target_space_id,target_project_id,target_type_id) = ($3,$8,$4))
	AND (cardinality(CASE WHEN source_space_id = $3 THEN source_workflow_ids ELSE target_workflow_ids END) = 0
		OR $5 = ANY(CASE WHEN source_space_id = $3 THEN source_workflow_ids ELSE target_workflow_ids END))
	AND EXISTS (SELECT 1 FROM accessible_projects project
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id) = (relation.tenant_id, project.id)
		WHERE project.space_id = CASE WHEN relation.source_space_id = $3 THEN relation.target_space_id ELSE relation.source_space_id END
		AND project.id = CASE WHEN relation.source_space_id = $3 THEN relation.target_project_id ELSE relation.source_project_id END
		AND (NOT $7::boolean OR project.editor)
		AND kind.id = CASE WHEN relation.source_space_id = $3 THEN relation.target_type_id ELSE relation.source_type_id END
		AND ($6 = false OR kind.visibility = 'project')
		AND (project.admin OR cardinality(kind.read_group_ids) = 0 OR `

func crossSpaceLinkOptionsForAccess(ctx context.Context, tx *sql.Tx, actor actor, anchor crossspacemodel.LinkRecord, editor bool) ([]crossspacebiz.CrossSpaceRelation, error) {
	identity, member := actor.MemberID, actor.MemberID
	if actor.IsApplication() {
		identity, member = actor.InstallationID, ""
	}
	args := []any{actor.TenantID, identity, anchor.SpaceID, anchor.TypeID, anchor.FlowKey, actor.IsApplication(), editor, anchor.ProjectID, member}
	remainder := crossSpaceLinkOptionsSQL +
		authzsql.ActivePermissionGroup(authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"), authzsql.Param(9), authzsql.GroupIDsColumn(authzsql.Table("kind"))) +
		`)) ORDER BY id COLLATE "C"`
	var rows *sql.Rows
	var err error
	if actor.IsApplication() {
		rows, err = tx.QueryContext(ctx, `WITH `+crossSpaceApplicationProjectsSQL+remainder, args...)
	} else {
		rows, err = tx.QueryContext(ctx, `WITH `+crossSpaceMemberProjectsSQL+remainder, args...)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanCrossSpaceRelation)
}

func (s *Service) ListCrossSpaceLinkCandidates(ctx context.Context, actor actor, projectID, recordID string, input crossspacebiz.CrossSpaceCandidateQueryInput) (crossspacebiz.CrossSpaceCandidatePage, error) {
	limit, err := crossSpacePageLimit(input.Limit)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	input.Search = strings.TrimSpace(input.Search)
	if (input.RelationID == "") == (input.ViewID == "") ||
		(input.RelationID != "" && !crossspacemodel.ValidIdentifier(input.RelationID)) ||
		!validRelatedViewSource(input.ViewID, input.SourceID) || (input.Adjustable && input.ViewID == "") {
		return crossspacebiz.CrossSpaceCandidatePage{}, invalid("invalid_cross_space_link_query", "请选择有效的跨空间关系和搜索条件")
	}
	if input.Adjustable && (input.Search == "" || !crossspacemodel.ValidCandidateSearch(input.Search)) {
		return crossspacebiz.CrossSpaceCandidatePage{}, invalid("invalid_search", "请输入有效的待调整工作项搜索词")
	}
	if !crossspacemodel.ValidCandidateSearch(input.Search) {
		return crossspacebiz.CrossSpaceCandidatePage{}, invalid("invalid_cross_space_link_query", "请选择有效的跨空间关系和搜索条件")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	defer tx.Rollback()
	if input.ViewID != "" {
		page, err := s.listCrossSpaceViewCandidates(ctx, tx, actor, projectID, recordID, input, limit)
		if err != nil {
			return crossspacebiz.CrossSpaceCandidatePage{}, err
		}
		return page, tx.Commit()
	}
	anchor, err := s.readCrossSpaceLinkAnchorAccess(ctx, tx, actor, projectID, recordID, true)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	options, err := crossSpaceLinkOptionsForAccess(ctx, tx, actor, anchor.LinkRecord, false)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	index := slices.IndexFunc(options, func(relation crossspacebiz.CrossSpaceRelation) bool { return relation.ID == input.RelationID })
	if index < 0 {
		return crossspacebiz.CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	relation := options[index]
	var target CrossSpaceRelationEndpoint
	switch {
	case anchor.Matches(relation.Source):
		target = relation.Target
	case anchor.Matches(relation.Target):
		target = relation.Source
	default:
		return crossspacebiz.CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	var bindingsRevision int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM project_cross_space_field_binding_revisions
		WHERE (tenant_id,project_id) = ($1,$2)),0)`, actor.TenantID, projectID).Scan(&bindingsRevision); err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	scope := crossspacemodel.LinkCursorScope(actor, projectID, recordID, relation.ID, input.Search,
		strconv.FormatInt(anchor.Revision, 10), strconv.FormatInt(bindingsRevision, 10), strconv.FormatInt(relation.Revision, 10))
	position, err := crossspacemodel.DecodeCursor(input.Cursor, scope, true)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	if anchor.TypeDisabled {
		return crossspacebiz.CrossSpaceCandidatePage{Items: []crossspacemodel.CrossSpaceRecordEndpoint{}}, tx.Commit()
	}
	page, err := s.crossSpaceCandidateItems(ctx, tx, actor, anchor.LinkRecord, relation.ID, target, input.Search, position, limit, scope, false, "", nil)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	return page, tx.Commit()
}

func (s *Service) listCrossSpaceViewCandidates(ctx context.Context, tx *sql.Tx, actor actor, projectID, recordID string,
	input crossspacebiz.CrossSpaceCandidateQueryInput, limit int) (crossspacebiz.CrossSpaceCandidatePage, error) {
	if err := s.collaborators.LinkRead.AuthorizeCandidateForm(ctx, tx, actor, projectID); err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	anchor, err := s.readCrossSpaceLinkAnchorAccess(ctx, tx, actor, projectID, recordID, true)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	if err := s.collaborators.LinkRead.RequireCandidateUpdate(ctx, tx, actor, anchor); err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	view, err := s.collaborators.LinkRead.ResolveView(ctx, tx, actor, anchor, input.ViewID, input.SourceID)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	operation := "detail_view_candidates"
	if input.Adjustable {
		operation = "detail_view_adjustable_candidates"
	}
	scope, err := view.ReadScope(ctx, operation, input.Search)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	var bounded crossspacemodel.ViewCandidateFilter
	if view.Direction != "" && !anchor.TypeDisabled {
		bounded, err = view.CandidateFilter(ctx, input, scope)
		if err != nil {
			return crossspacebiz.CrossSpaceCandidatePage{}, err
		}
		scope = bounded.Scope
	}
	position, err := crossspacemodel.DecodeCursor(input.Cursor, scope, true)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	if view.Direction == "" || anchor.TypeDisabled {
		return crossspacebiz.CrossSpaceCandidatePage{Items: []crossspacemodel.CrossSpaceRecordEndpoint{}}, nil
	}
	if input.Adjustable && !view.AdjustmentSearchAvailable {
		return crossspacebiz.CrossSpaceCandidatePage{}, conflict("related_view_adjustment_unsupported", "当前条件无法自动调整，请先手动编辑工作项后再关联")
	}
	filter, windowLimit := view.Filter, limit
	const adjustableScanLimit = 50
	if input.Adjustable {
		filter, windowLimit = nil, adjustableScanLimit
	} else if bounded.Apply != nil {
		windowLimit = max(limit, adjustableScanLimit)
	}
	page, err := s.crossSpaceCandidateItems(ctx, tx, actor, anchor.LinkRecord, view.Relation.ID, view.Peer, input.Search, position, windowLimit, scope, true, view.Direction, filter)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	if bounded.Apply != nil {
		page, err = bounded.Apply(ctx, page, limit)
		if err != nil {
			return crossspacebiz.CrossSpaceCandidatePage{}, err
		}
	}
	page.ViewGuard = &view.Guard
	page.AdjustmentSearchAvailable = view.AdjustmentSearchAvailable
	return page, nil
}
