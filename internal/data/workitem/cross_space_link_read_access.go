package workitem

import (
	"context"
	"database/sql"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
)

// CrossSpaceLinkReadAccess reuses work-item grants and saved related-view logic.
func (s *Service) CrossSpaceLinkReadAccess(scopes crossspacetx.CandidateScopeEvaluator) crossspacetx.LinkReadCollaborators {
	return crossspacetx.LinkReadCollaborators{
		LoadAnchor: loadCrossSpaceLinkReadAnchor,
		ResolveView: func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, anchor crossspacemodel.LinkReadAnchor, viewID, sourceID string) (crossspacemodel.LinkView, error) {
			return s.resolveCrossSpaceLinkReadView(ctx, tx, actor, anchor, viewID, sourceID, scopes)
		},
		AuthorizeCandidateForm: func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID string) error {
			subject, err := crossSpaceWorkItemActor(actor)
			if err != nil {
				return err
			}
			if automationExecutionForActor(ctx, subject) != nil {
				return applicationOperationForbidden()
			}
			_, _, err = authorizeRecordForm(ctx, tx, subject, projectID, true)
			return err
		},
		RequireCandidateUpdate: func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, anchor crossspacemodel.LinkReadAnchor) error {
			subject, err := crossSpaceWorkItemActor(actor)
			if err != nil {
				return err
			}
			access, err := loadRecordAccess(ctx, tx, subject, anchor.ProjectID)
			if err != nil {
				return err
			}
			return requireCrossSpaceLinkRecordUpdate(ctx, access, anchor.ID)
		},
		RequireCreateOptions: func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, anchor crossspacemodel.LinkReadAnchor) error {
			subject, err := crossSpaceWorkItemActor(actor)
			if err != nil {
				return err
			}
			if _, _, err := authorizeRecordForm(ctx, tx, subject, anchor.ProjectID, true); err != nil {
				return err
			}
			access, err := loadRecordAccess(ctx, tx, subject, anchor.ProjectID)
			if err != nil {
				return err
			}
			return requireCrossSpaceLinkRecordUpdate(ctx, access, anchor.ID)
		},
		ReadCreatableType: readCrossSpaceCreatableType,
		FilterOperand:     crossSpaceRelatedFilterOperand,
	}
}

func loadCrossSpaceLinkReadAnchor(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, recordID string, activeOnly bool) (crossspacemodel.LinkReadAnchor, error) {
	subject, err := crossSpaceWorkItemActor(actor)
	if err != nil {
		return crossspacemodel.LinkReadAnchor{}, err
	}
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, subject, projectID, recordID, activeOnly)
	if err != nil {
		return crossspacemodel.LinkReadAnchor{}, err
	}
	return crossspacemodel.LinkReadAnchor{
		LinkRecord: crossSpaceLinkRecordValue(anchor.crossSpaceLinkRecord), ConfigRevision: anchor.configRevision, Admin: anchor.access.admin,
	}, nil
}

func (s *Service) resolveCrossSpaceLinkReadView(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, input crossspacemodel.LinkReadAnchor,
	viewID, sourceID string, scopes crossspacetx.CandidateScopeEvaluator,
) (crossspacemodel.LinkView, error) {
	subject, err := crossSpaceWorkItemActor(actor)
	if err != nil {
		return crossspacemodel.LinkView{}, err
	}
	access := newRecordAccess(tx, subject, input.ProjectID)
	access.admin = input.Admin
	anchor := crossSpaceLinkReadAnchor{
		crossSpaceLinkRecord: crossSpaceLinkRecord{
			CrossSpaceRecordEndpoint: input.CrossSpaceRecordEndpoint, flowKey: input.FlowKey, businessLineID: input.BusinessLineID,
			draftValues: input.DraftValues, draftPathLinks: input.DraftPathLinks, typeDisabled: input.TypeDisabled, archived: input.Archived,
		},
		configRevision: input.ConfigRevision, access: access,
	}
	view, err := resolveCrossSpaceRelatedView(ctx, anchor, viewID, sourceID)
	if err != nil {
		return crossspacemodel.LinkView{}, err
	}
	columns := make([]crossspacemodel.RecordLinkViewColumn, 0, len(view.configured.definition.Columns))
	for _, column := range view.configured.definition.Columns {
		if column.Kind != "field" {
			columns = append(columns, crossspacemodel.RecordLinkViewColumn{Kind: column.Kind})
		}
	}
	guard := crossspacemodel.CrossSpaceRelatedViewGuard{
		ViewID: view.configured.definition.ID, SourceID: view.source.ID, Snapshot: view.scope(anchor, "detail_view_write", ""),
		ExpectedConfigRevision: anchor.configRevision, ExpectedCrossSpaceFieldBindingsRevision: view.bindingRevision,
		ExpectedRelationRevision: view.relation.Revision,
	}
	return crossspacemodel.LinkView{
		Relation: view.relation, Peer: view.peer, Direction: view.selection.direction, Filter: view.source.CrossSpaceFilter,
		Columns: columns, WorkflowIDs: view.source.WorkflowIDs, Guard: guard,
		AdjustmentSearchAvailable: relatedViewAdjustmentSearchAvailable(nil, view.source.CrossSpaceFilter, nil),
		Scope:                     func(operation, search string) string { return view.scope(anchor, operation, search) },
		ReadScope: func(ctx context.Context, operation, search string) (string, error) {
			scope := view.scope(anchor, operation, search)
			if view.source.CrossSpaceFilter == nil || view.selection.relationID == "" {
				return scope, nil
			}
			stamp, err := detailRelatedPeerProjectStamp(ctx, anchor.access, view.peer)
			if err != nil {
				return "", err
			}
			return recordQueryChecksum([]byte(scope + "\x00" + stamp)), nil
		},
		ProjectLabels: func(ctx context.Context, items []crossspacemodel.CrossSpaceRecordLink) error {
			return projectCrossSpaceRelatedViewLabels(ctx, tx, subject.TenantID(), items, view.configured.definition.Columns)
		},
		CandidateFilter: func(ctx context.Context, input crossspacemodel.CrossSpaceCandidateQueryInput, scope string) (crossspacemodel.ViewCandidateFilter, error) {
			saved, err := loadRelatedViewCandidateFilter(ctx, anchor, view.configured, view.source.ID)
			if err != nil {
				return crossspacemodel.ViewCandidateFilter{}, err
			}
			result := crossspacemodel.ViewCandidateFilter{Scope: saved.cursorScope(scope)}
			if input.Adjustable || saved.active() {
				result.Apply = func(ctx context.Context, window crossspacemodel.CrossSpaceCandidatePage, limit int) (crossspacemodel.CrossSpaceCandidatePage, error) {
					return s.filterBoundedCrossSpaceViewCandidates(ctx, anchor, view, input, window, limit, result.Scope, saved, scopes)
				}
			}
			return result, nil
		},
	}, nil
}

func readCrossSpaceCreatableType(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, option crossspacemodel.CrossSpaceRelatedViewCreateOption, admin bool) (crossspacemodel.FieldBindingType, bool, error) {
	subject, err := crossSpaceWorkItemActor(actor)
	if err != nil {
		return crossspacemodel.FieldBindingType{}, false, err
	}
	access := newRecordAccess(tx, subject, option.ProjectID)
	access.admin, access.projectEditor = admin, !subject.IsApplication()
	if err := access.loadCreatableRecordType(ctx, option.TypeID, false); err != nil {
		if domain, ok := errs.As(err); ok && domain.Status == 403 {
			return crossspacemodel.FieldBindingType{}, false, nil
		}
		return crossspacemodel.FieldBindingType{}, false, err
	}
	definition, err := loadProjectDefinition(ctx, tx, subject.TenantID(), option.ProjectID, option.ConfigRevision)
	if err != nil {
		return crossspacemodel.FieldBindingType{}, false, err
	}
	kind, err := configuredProjectType(definition, option.TypeID)
	if err != nil {
		return crossspacemodel.FieldBindingType{}, false, err
	}
	return crossspacemodel.FieldBindingType{ID: kind.ID, WorkflowIDs: kind.WorkflowIDs, Fields: kind.CrossSpaceFields}, true, nil
}

func projectCrossSpaceRelatedViewLabels(ctx context.Context, tx *sql.Tx, tenantID string, items []crossspacemodel.CrossSpaceRecordLink,
	columns []configmodel.ProjectRelatedViewColumn,
) error {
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
	rows, err := tx.QueryContext(ctx, `SELECT r.project_id, r.id, CASE WHEN $4 THEN `+recordLinkStatusLabelSQL+` ELSE '' END,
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
