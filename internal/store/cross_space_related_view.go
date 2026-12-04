package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"slices"
	"strconv"

	"ones.local/backend/internal/authzsql"
)

type CrossSpaceRelatedViewGuard struct {
	ViewID                                  string `json:"viewId"`
	SourceID                                string `json:"sourceId"`
	Snapshot                                string `json:"snapshot"`
	ExpectedConfigRevision                  int64  `json:"expectedConfigRevision"`
	ExpectedCrossSpaceFieldBindingsRevision int64  `json:"expectedCrossSpaceFieldBindingsRevision"`
	ExpectedRelationRevision                int64  `json:"expectedRelationRevision"`
}

func (guard CrossSpaceRelatedViewGuard) Validate() error {
	if guard.ViewID == "" || !validRelatedViewSource(guard.ViewID, guard.SourceID) ||
		len(guard.Snapshot) != base64.RawURLEncoding.EncodedLen(sha256.Size) || guard.ExpectedConfigRevision < 1 ||
		guard.ExpectedCrossSpaceFieldBindingsRevision < 1 || guard.ExpectedRelationRevision < 1 {
		return invalid("invalid_cross_space_view_guard", "请选择有效的跨空间关联视图及其配置版本")
	}
	if snapshot, err := base64.RawURLEncoding.Strict().DecodeString(guard.Snapshot); err != nil || len(snapshot) != sha256.Size {
		return invalid("invalid_cross_space_view_guard", "请选择有效的跨空间关联视图及其配置版本")
	}
	return nil
}

type crossSpaceResolvedRelatedView struct {
	configured      configuredDetailLinkView
	source          ProjectDetailRelatedViewSource
	bindingRevision int64
	relation        CrossSpaceRelation
	selection       crossSpaceLinkSelection
	peer            CrossSpaceRelationEndpoint
}

func resolveCrossSpaceRelatedView(ctx context.Context, anchor crossSpaceLinkReadAnchor, viewID, sourceID string) (crossSpaceResolvedRelatedView, error) {
	access := anchor.access
	view, err := findConfiguredDetailLinkView(ctx, access, anchor.ID, anchor.configRevision, viewID)
	if err != nil {
		return crossSpaceResolvedRelatedView{}, err
	}
	source, err := view.source(sourceID)
	if err != nil {
		return crossSpaceResolvedRelatedView{}, err
	}
	return resolveConfiguredCrossSpaceRelatedView(ctx, anchor, view, source)
}

func resolveCrossSpaceLinkWriteView(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID string,
	guard CrossSpaceRelatedViewGuard) (crossSpaceResolvedRelatedView, error) {
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, projectID, recordID)
	if err != nil {
		return crossSpaceResolvedRelatedView{}, err
	}
	anchor.access.writing = true
	view, err := resolveCrossSpaceRelatedView(ctx, anchor, guard.ViewID, guard.SourceID)
	if err != nil {
		return crossSpaceResolvedRelatedView{}, err
	}
	return view, view.checkGuard(anchor, guard)
}

func resolveConfiguredCrossSpaceRelatedView(ctx context.Context, anchor crossSpaceLinkReadAnchor, view configuredDetailLinkView,
	source ProjectDetailRelatedViewSource) (crossSpaceResolvedRelatedView, error) {
	if source.CrossSpaceFieldID == "" {
		return crossSpaceResolvedRelatedView{}, recordLinkViewUnavailable()
	}
	bindingRevision, relation, err := crossSpaceRelatedViewBinding(ctx, anchor, view.anchorType, source.CrossSpaceFieldID)
	if err != nil {
		return crossSpaceResolvedRelatedView{}, err
	}
	resolved := crossSpaceResolvedRelatedView{configured: view, source: source, bindingRevision: bindingRevision, relation: relation}
	if relation.State == crossSpaceRelationActive {
		switch {
		case anchor.matches(relation.Source):
			resolved.selection = crossSpaceLinkSelection{relationID: relation.ID, direction: recordLinkOutbound}
			resolved.peer = relation.Target
		case anchor.matches(relation.Target):
			resolved.selection = crossSpaceLinkSelection{relationID: relation.ID, direction: recordLinkInbound}
			resolved.peer = relation.Source
		}
	}
	if resolved.selection.relationID != "" && len(source.WorkflowIDs) != 0 {
		workflowIDs := source.WorkflowIDs
		if len(resolved.peer.WorkflowIDs) != 0 {
			workflowIDs = slices.DeleteFunc(slices.Clone(workflowIDs), func(id string) bool {
				return !slices.Contains(resolved.peer.WorkflowIDs, id)
			})
		}
		// An empty approval list means unrestricted. An empty intersection of
		// two scopes, however, must never become an unrestricted endpoint.
		if len(workflowIDs) == 0 {
			resolved.selection = crossSpaceLinkSelection{}
		}
		resolved.peer.WorkflowIDs = workflowIDs
	}
	return resolved, nil
}

func (view crossSpaceResolvedRelatedView) scope(anchor crossSpaceLinkReadAnchor, operation, search string) string {
	scope := crossSpaceCursorScope(anchor.access.actor, anchor.ProjectID, anchor.ID, view.relation.ID, search,
		operation, view.configured.formID, view.configured.definition.ID, view.source.ID, strconv.FormatInt(anchor.configRevision, 10),
		string(view.configured.anchorRevision), strconv.FormatInt(view.bindingRevision, 10), strconv.FormatInt(view.relation.Revision, 10))
	if view.configured.anchorOperandState != "" {
		scope = recordQueryChecksum([]byte(scope + "\x00" + view.configured.anchorOperandState))
	}
	return scope
}

func (view crossSpaceResolvedRelatedView) readScope(ctx context.Context, anchor crossSpaceLinkReadAnchor, operation, search string) (string, error) {
	scope := view.scope(anchor, operation, search)
	if view.source.CrossSpaceFilter == nil || view.selection.relationID == "" {
		return scope, nil
	}
	stamp, err := detailRelatedPeerProjectStamp(ctx, anchor.access, view.peer)
	if err != nil {
		return "", err
	}
	return recordQueryChecksum([]byte(scope + "\x00" + stamp)), nil
}

func (view crossSpaceResolvedRelatedView) guard(anchor crossSpaceLinkReadAnchor) CrossSpaceRelatedViewGuard {
	return CrossSpaceRelatedViewGuard{
		ViewID: view.configured.definition.ID, SourceID: view.source.ID, Snapshot: view.scope(anchor, "detail_view_write", ""),
		ExpectedConfigRevision: anchor.configRevision, ExpectedCrossSpaceFieldBindingsRevision: view.bindingRevision,
		ExpectedRelationRevision: view.relation.Revision,
	}
}

func (view crossSpaceResolvedRelatedView) checkGuard(anchor crossSpaceLinkReadAnchor, guard CrossSpaceRelatedViewGuard) error {
	if guard.ExpectedConfigRevision != anchor.configRevision {
		return conflict("stale_config_revision", "项目配置已更新，请重新打开关联视图")
	}
	if guard.ExpectedCrossSpaceFieldBindingsRevision != view.bindingRevision {
		return conflict("stale_cross_space_field_bindings_revision", "跨空间关联字段绑定已变更，请重新打开关联视图")
	}
	if guard.ExpectedRelationRevision != view.relation.Revision {
		return staleCrossSpaceViewRelation()
	}
	if guard.ViewID != view.configured.definition.ID || guard.SourceID != view.source.ID ||
		guard.Snapshot != view.scope(anchor, "detail_view_write", "") {
		return conflict("stale_cross_space_view", "工作项或关联视图已更新，请重新打开关联视图")
	}
	if view.selection.relationID == "" {
		return crossSpaceLinkUnavailable()
	}
	return nil
}

func staleCrossSpaceViewRelation() error {
	return conflict("stale_cross_space_relation_revision", "跨空间关系已变更，请重新打开关联视图")
}

func listCrossSpaceViewCandidates(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID string,
	input CrossSpaceCandidateQueryInput, limit int) (CrossSpaceCandidatePage, error) {
	if automationExecutionForActor(ctx, actor) != nil {
		return CrossSpaceCandidatePage{}, applicationOperationForbidden()
	}
	if _, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true); err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, projectID, recordID)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	if err := requireCrossSpaceLinkRecordUpdate(ctx, access, recordID); err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	view, err := resolveCrossSpaceRelatedView(ctx, anchor, input.ViewID, input.SourceID)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	operation := "detail_view_candidates"
	if input.Adjustable {
		operation = "detail_view_adjustable_candidates"
	}
	scope, err := view.readScope(ctx, anchor, operation, input.Search)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	var saved relatedViewCandidateFilter
	if view.selection.relationID != "" && !anchor.typeDisabled {
		saved, err = loadRelatedViewCandidateFilter(ctx, anchor, view.configured, view.source.ID)
		if err != nil {
			return CrossSpaceCandidatePage{}, err
		}
		scope = saved.cursorScope(scope)
	}
	position, err := decodeCrossSpaceCursor(input.Cursor, scope, true)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	if view.selection.relationID == "" || anchor.typeDisabled {
		return CrossSpaceCandidatePage{Items: []CrossSpaceRecordEndpoint{}}, nil
	}
	available := relatedViewAdjustmentSearchAvailable(nil, view.source.CrossSpaceFilter, nil)
	if input.Adjustable && !available {
		return CrossSpaceCandidatePage{}, unsupportedRelatedViewAdjustment()
	}
	var page CrossSpaceCandidatePage
	if input.Adjustable || saved.active() {
		page, err = listBoundedCrossSpaceViewCandidates(ctx, anchor, view, input, position, limit, scope, saved)
	} else {
		page, err = crossSpaceCandidateItems(ctx, tx, actor, anchor.crossSpaceLinkRecord, view.selection.relationID, view.peer,
			input.Search, position, limit, scope, true, view.selection.direction, view.source.CrossSpaceFilter)
	}
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	guard := view.guard(anchor)
	page.ViewGuard = &guard
	page.AdjustmentSearchAvailable = available
	return page, nil
}

// Keep the picker within the same current type action policy that the write
// checks again under the project locks.
func crossSpaceViewCandidateUpdateSQL(member string, application bool) string {
	actionRule := authzsql.ActionPolicy(authzsql.Table("kind"), authzsql.Update).Parenthesized()
	rule := actionRule.SQL()
	noRule := `COALESCE(jsonb_typeof(` + rule + `) <> 'object', true)`
	if application {
		return `(` + noRule + ` OR ` + rule + `->'applications' = 'true'::jsonb)`
	}
	return `(project.admin OR ` + noRule + `
		OR (` + rule + `->'projectEditors' = 'true'::jsonb AND project.editor)
		OR (` + rule + `->'creator' = 'true'::jsonb AND r.created_by_member_id = ` + member + `)
		OR (` + rule + `->'assignees' = 'true'::jsonb AND EXISTS (
			SELECT 1 FROM record_assignees a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.member_id) = (r.tenant_id,r.project_id,r.id,` + member + `)))
		OR EXISTS (SELECT 1 FROM record_role_assignments a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.member_id) = (r.tenant_id,r.project_id,r.id,` + member + `)
			AND (` + rule + `->'roleIds') ? a.role_id)
		OR ` + authzsql.ActivePermissionGroup(authzsql.Ref("r.tenant_id"), authzsql.Ref("r.project_id"), authzsql.Ref(member), authzsql.CandidateActionGroupIDs(actionRule)) + `)`
}

func readCrossSpaceRelatedViewPage(ctx context.Context, anchor crossSpaceLinkReadAnchor, viewID, sourceID, cursor string, limit int) (CrossSpaceLinkPage, error) {
	access := anchor.access
	view, err := resolveCrossSpaceRelatedView(ctx, anchor, viewID, sourceID)
	if err != nil {
		return CrossSpaceLinkPage{}, err
	}
	scope, err := view.readScope(ctx, anchor, "detail_view", "")
	if err != nil {
		return CrossSpaceLinkPage{}, err
	}
	position, err := decodeCrossSpaceCursor(cursor, scope, false)
	if err != nil {
		return CrossSpaceLinkPage{}, err
	}
	page := CrossSpaceLinkPage{
		Items: []CrossSpaceRecordLink{}, Relations: []CrossSpaceRelation{}, ConfigRevision: anchor.configRevision,
		SourceID:    sourceID,
		ViewColumns: make([]RecordLinkViewColumn, 0, len(view.configured.definition.Columns)),
	}
	for _, column := range view.configured.definition.Columns {
		if column.Kind == "field" {
			continue
		}
		page.ViewColumns = append(page.ViewColumns, RecordLinkViewColumn{Kind: column.Kind})
	}
	if view.selection.relationID == "" {
		return page, nil
	}
	page.Items, err = crossSpaceLinkItems(ctx, access.tx, access.actor, anchor.crossSpaceLinkRecord,
		view.selection, position.ID, limit+1, &view.source)
	if err != nil {
		return CrossSpaceLinkPage{}, err
	}
	page.setContinuation(scope, limit)
	if err := projectCrossSpaceRelatedViewLabels(ctx, access.tx, access.actor.TenantID, page.Items, view.configured.definition.Columns); err != nil {
		return CrossSpaceLinkPage{}, err
	}
	return page, nil
}

func crossSpaceRelatedViewBinding(ctx context.Context, anchor crossSpaceLinkReadAnchor, kind ProjectWorkItemType, fieldID string) (int64, CrossSpaceRelation, error) {
	if !slices.ContainsFunc(kind.CrossSpaceFields, func(field ProjectCrossSpaceFieldDefinition) bool {
		return field.ID == fieldID && field.applies(crossSpaceFieldDetail, anchor.flowKey)
	}) {
		return 0, CrossSpaceRelation{}, nil
	}
	tx, tenantID := anchor.access.tx, anchor.access.actor.TenantID
	bindings, err := loadCrossSpaceFieldBindings(ctx, tx, tenantID, anchor.ProjectID)
	if err != nil {
		return 0, CrossSpaceRelation{}, err
	}
	id := crossSpaceFieldRelationIDs(bindings.Bindings, anchor.TypeID)[fieldID]
	if id == "" {
		return bindings.Revision, CrossSpaceRelation{}, nil
	}
	relation, err := loadCrossSpaceRelation(ctx, tx, tenantID, id, false)
	var domain *Error
	if errors.As(err, &domain) && domain.Code == "cross_space_relation_not_found" {
		return bindings.Revision, CrossSpaceRelation{ID: id}, nil
	}
	return bindings.Revision, relation, err
}

func projectCrossSpaceRelatedViewLabels(ctx context.Context, tx *sql.Tx, tenantID string, items []CrossSpaceRecordLink,
	columns []ProjectRelatedViewColumn) error {
	var status, typeName bool
	for _, column := range columns {
		status = status || column.Kind == "status"
		typeName = typeName || column.Kind == "type"
	}
	if len(items) == 0 || (!status && !typeName) {
		return nil
	}
	positions := make(map[[2]string]int, len(items))
	projects := make([]string, 0, len(items))
	records := make([]string, 0, len(items))
	for index, item := range items {
		record := item.Record
		positions[[2]string{record.ProjectID, record.ID}] = index
		projects = append(projects, record.ProjectID)
		records = append(records, record.ID)
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT r.project_id, r.id, CASE WHEN $4 THEN `+recordLinkStatusLabelSQL+` ELSE '' END,
			CASE WHEN $5 THEN kind.name ELSE '' END
		FROM unnest($2::text[], $3::uuid[]) AS selected(project_id, record_id)
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, selected.project_id, selected.record_id)
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		JOIN project_config_revisions config ON (config.tenant_id, config.project_id, config.revision) = (r.tenant_id, r.project_id, r.config_revision)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)`, tenantID, projects, records, status, typeName)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var projectID, recordID, statusLabel, name string
		if err := rows.Scan(&projectID, &recordID, &statusLabel, &name); err != nil {
			return err
		}
		record := &items[positions[[2]string{projectID, recordID}]].Record
		record.StatusLabel, record.TypeName = statusLabel, name
	}
	return rows.Err()
}
