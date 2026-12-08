package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/workitemkit"
)

func crossSpaceLinkReadCollaborators(workItemWriter workitemkit.Writer) crossspacekit.LinkReadCollaborators {
	return crossspacekit.LinkReadCollaborators{
		LoadAnchor: loadCrossSpaceLinkReadAnchor,
		ResolveView: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, readAnchor crossspacekit.LinkReadAnchor, viewID, sourceID string) (crossspacekit.LinkView, error) {
			return resolveCrossSpaceLinkReadView(workitemkit.WithWriter(ctx, workItemWriter), tx, actor, readAnchor, viewID, sourceID, workItemWriter)
		},
		AuthorizeCandidateForm: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, projectID string) error {
			principal := crossSpacePrincipal(actor)
			if automationExecutionForActor(ctx, principal) != nil {
				return applicationOperationForbidden()
			}
			_, _, err := authorizeRecordForm(ctx, tx, principal, projectID, true)
			return err
		},
		RequireCandidateUpdate: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, anchor crossspacekit.LinkReadAnchor) error {
			access, err := loadRecordAccess(ctx, tx, crossSpacePrincipal(actor), anchor.ProjectID)
			if err != nil {
				return err
			}
			return requireCrossSpaceLinkRecordUpdate(ctx, access, anchor.ID)
		},
		RequireCreateOptions: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, anchor crossspacekit.LinkReadAnchor) error {
			return requireCrossSpaceViewCreationAccess(ctx, storedCrossSpaceLinkReadAnchor(tx, actor, anchor))
		},
		ReadCreatableType: readCrossSpaceCreatableType,
		FilterOperand:     crossSpaceRelatedFilterOperand,
	}
}

func loadCrossSpaceLinkReadAnchor(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, projectID, recordID string) (crossspacekit.LinkReadAnchor, error) {
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, crossSpacePrincipal(actor), projectID, recordID)
	if err != nil {
		return crossspacekit.LinkReadAnchor{}, err
	}
	record := anchor.crossSpaceLinkRecord
	return crossspacekit.LinkReadAnchor{
		LinkRecord: crossspacekit.LinkRecord{CrossSpaceRecordEndpoint: record.CrossSpaceRecordEndpoint,
			FlowKey: record.flowKey, BusinessLineID: record.businessLineID, DraftValues: record.draftValues,
			DraftPathLinks: record.draftPathLinks, TypeDisabled: record.typeDisabled},
		ConfigRevision: anchor.configRevision, Admin: anchor.access.admin,
	}, nil
}

func storedCrossSpaceLinkReadAnchor(tx *sql.Tx, actor crossspacekit.Actor, anchor crossspacekit.LinkReadAnchor) crossSpaceLinkReadAnchor {
	return crossSpaceLinkReadAnchor{
		crossSpaceLinkRecord: crossSpaceLinkRecord{
			CrossSpaceRecordEndpoint: anchor.CrossSpaceRecordEndpoint, flowKey: anchor.FlowKey, businessLineID: anchor.BusinessLineID,
			draftValues: anchor.DraftValues, draftPathLinks: anchor.DraftPathLinks, typeDisabled: anchor.TypeDisabled,
		},
		configRevision: anchor.ConfigRevision, access: recordAccess{tx: tx, actor: crossSpacePrincipal(actor), projectID: anchor.ProjectID, admin: anchor.Admin},
	}
}

func resolveCrossSpaceLinkReadView(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, readAnchor crossspacekit.LinkReadAnchor, viewID, sourceID string, workItemWriter workitemkit.Writer) (crossspacekit.LinkView, error) {
	anchor := storedCrossSpaceLinkReadAnchor(tx, actor, readAnchor)
	view, err := resolveCrossSpaceRelatedView(ctx, anchor, viewID, sourceID)
	if err != nil {
		return crossspacekit.LinkView{}, err
	}
	columns := make([]crossspacekit.RecordLinkViewColumn, 0, len(view.configured.definition.Columns))
	for _, column := range view.configured.definition.Columns {
		if column.Kind != "field" {
			columns = append(columns, crossspacekit.RecordLinkViewColumn{Kind: column.Kind})
		}
	}
	return crossspacekit.LinkView{
		Relation: view.relation, Peer: view.peer, Direction: view.selection.direction, Filter: view.source.CrossSpaceFilter,
		Columns: columns, WorkflowIDs: view.source.WorkflowIDs, Guard: view.guard(anchor),
		AdjustmentSearchAvailable: relatedViewAdjustmentSearchAvailable(nil, view.source.CrossSpaceFilter, nil),
		Scope:                     func(operation, search string) string { return view.scope(anchor, operation, search) },
		ReadScope: func(ctx context.Context, operation, search string) (string, error) {
			return view.readScope(ctx, anchor, operation, search)
		},
		ProjectLabels: func(ctx context.Context, items []crossspacekit.CrossSpaceRecordLink) error {
			return projectCrossSpaceRelatedViewLabels(ctx, tx, actor.TenantID, items, view.configured.definition.Columns)
		},
		CandidateFilter: func(ctx context.Context, input crossspacekit.CrossSpaceCandidateQueryInput, scope string) (crossspacekit.ViewCandidateFilter, error) {
			saved, err := loadRelatedViewCandidateFilter(ctx, anchor, view.configured, view.source.ID)
			if err != nil {
				return crossspacekit.ViewCandidateFilter{}, err
			}
			result := crossspacekit.ViewCandidateFilter{Scope: saved.cursorScope(scope)}
			if input.Adjustable || saved.active() {
				result.Apply = func(ctx context.Context, window crossspacekit.CrossSpaceCandidatePage, limit int) (crossspacekit.CrossSpaceCandidatePage, error) {
					return filterBoundedCrossSpaceViewCandidates(workitemkit.WithWriter(ctx, workItemWriter), anchor, view, input, window, limit, result.Scope, saved)
				}
			}
			return result, nil
		},
	}, nil
}

func readCrossSpaceCreatableType(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, option crossspacekit.CrossSpaceRelatedViewCreateOption, admin bool) (crossspacekit.FieldBindingType, bool, error) {
	principal := crossSpacePrincipal(actor)
	access := recordAccess{tx: tx, actor: principal, projectID: option.ProjectID, admin: admin,
		projectEditor: !principal.IsApplication(), groupAccess: &recordGroupAccess{}}
	if _, _, err := access.loadCreatableRecordType(ctx, option.TypeID, false); err != nil {
		var domain *Error
		if errors.As(err, &domain) && domain.Status == 403 {
			return crossspacekit.FieldBindingType{}, false, nil
		}
		return crossspacekit.FieldBindingType{}, false, err
	}
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID, option.ProjectID, option.ConfigRevision)
	if err != nil {
		return crossspacekit.FieldBindingType{}, false, err
	}
	kind, err := configuredProjectType(definition, option.TypeID)
	if err != nil {
		return crossspacekit.FieldBindingType{}, false, err
	}
	return crossspacekit.FieldBindingType{ID: kind.ID, WorkflowIDs: kind.WorkflowIDs, Fields: kind.CrossSpaceFields}, true, nil
}

func requireCrossSpaceViewCreationAccess(ctx context.Context, anchor crossSpaceLinkReadAnchor) error {
	tx, actor := anchor.access.tx, anchor.access.actor
	if _, _, err := authorizeRecordForm(ctx, tx, actor, anchor.ProjectID, true); err != nil {
		return err
	}
	access, err := loadRecordAccess(ctx, tx, actor, anchor.ProjectID)
	if err != nil {
		return err
	}
	policy, err := access.loadRecordActionAccess(ctx, anchor.ID)
	if err != nil || policy.policy.Update == nil {
		return err
	}
	record, err := findRecord(ctx, tx, actor.TenantID, anchor.ProjectID, anchor.ID)
	if err != nil {
		return err
	}
	return policy.require(ctx, access, record, policy.policy.Update, false)
}
