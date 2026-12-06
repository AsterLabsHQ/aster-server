package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/crossspacekit"
)

func crossSpaceLinkWriteCollaborators() crossspacekit.LinkWriteCollaborators {
	return crossspacekit.LinkWriteCollaborators{
		LockWriteProjects: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, projects []string) (map[string]int64, error) {
			return lockCrossSpaceLinkWriteProjects(ctx, tx, crossSpacePrincipal(actor), projects)
		},
		RequireWorkItemWriteScope: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, projectID string) error {
			_, err := projectRevisionForScope(ctx, tx, crossSpacePrincipal(actor), projectID, ApplicationScopeWorkItemsWrite, false)
			return err
		},
		RequireWorkItemReadScope: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor) error {
			return appInstallationAccess(ctx, tx, crossSpacePrincipal(actor), ApplicationScopeWorkItemsRead, false)
		},
		ReadProjectConfigRevision: func(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (int64, error) {
			var revision int64
			err := tx.QueryRowContext(ctx, `SELECT COALESCE(current_config_revision, 0)
				FROM projects WHERE tenant_id = $1 AND id = $2`, tenantID, projectID).Scan(&revision)
			return revision, err
		},
		RequireVisibleWorkItem: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, projectID, recordID string) error {
			access, err := loadRecordAccess(ctx, tx, crossSpacePrincipal(actor), projectID)
			if err != nil {
				return err
			}
			return access.requireRecordVisibility(ctx, recordID, true)
		},
		LoadWritableWorkItem: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, projectID, recordID string, fresh bool) (crossspacekit.LinkRecord, error) {
			record, err := writableCrossSpaceLinkRecord(ctx, tx, crossSpacePrincipal(actor), projectID, recordID, fresh)
			return crossspacekit.LinkRecord{
				CrossSpaceRecordEndpoint: record.CrossSpaceRecordEndpoint,
				FlowKey:                  record.flowKey, BusinessLineID: record.businessLineID, DraftValues: record.draftValues,
				DraftPathLinks: record.draftPathLinks, TypeDisabled: record.typeDisabled,
			}, err
		},
		ResolveWriteView: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, projectID, recordID string, guard CrossSpaceRelatedViewGuard) (crossspacekit.LinkView, error) {
			view, err := resolveCrossSpaceLinkWriteView(ctx, tx, crossSpacePrincipal(actor), projectID, recordID, guard)
			return crossspacekit.LinkView{Relation: view.relation, Peer: view.peer, Direction: view.selection.direction, Filter: view.source.CrossSpaceFilter}, err
		},
		RequireWorkItemFilter: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, projectID, recordID string, filter *CrossSpaceRelatedViewFilter) error {
			access, err := loadRecordWriteAccess(ctx, tx, crossSpacePrincipal(actor), projectID)
			if err != nil {
				return err
			}
			return requireCrossSpaceRelatedViewFilterMatch(ctx, access, filter, recordID)
		},
		RequireViewWriteFilter: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, projectID, recordID, viewID string, targets []RelatedViewAttachTarget) error {
			return requireCrossSpaceRelatedViewWriteFilter(ctx, tx, crossSpacePrincipal(actor), projectID, recordID, viewID, targets)
		},
		PlanFieldAdjustment: planCrossSpaceLinkFieldAdjustment,
		AppendLinkEvent: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, projectID, eventType, linkID string, data crossspacekit.LinkEvent) error {
			return appendEvent(ctx, tx, crossSpacePrincipal(actor), projectID, eventType, eventResource{Type: "cross_space_link", ID: linkID}, data)
		},
	}
}

func planCrossSpaceLinkFieldAdjustment(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, projectID, recordID string, revision int64,
	filter *CrossSpaceRelatedViewFilter,
) (crossspacekit.LinkFieldAdjustment, error) {
	access, err := loadRecordWriteAccess(ctx, tx, crossSpacePrincipal(actor), projectID)
	if err != nil {
		return crossspacekit.LinkFieldAdjustment{}, err
	}
	matches, err := crossSpaceRelatedViewFilterMatches(ctx, access, filter, recordID)
	if err != nil {
		return crossspacekit.LinkFieldAdjustment{}, err
	}
	item, err := planRelatedViewFieldAdjustments(ctx, access, revision, recordID, nil, filter, !matches)
	if err != nil {
		return crossspacekit.LinkFieldAdjustment{}, err
	}
	return crossspacekit.LinkFieldAdjustment{
		Item: item,
		Apply: func(ctx context.Context) error {
			return applyRelatedViewFieldAdjustments(ctx, access, item)
		},
	}, nil
}
