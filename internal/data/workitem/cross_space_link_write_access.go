package workitem

import (
	"context"
	"database/sql"
	"slices"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
)

// CrossSpaceLinkWriteAccess exposes work-item admission and prospective field
// changes to the cross-space link transaction.
func (s *Service) CrossSpaceLinkWriteAccess() crossspacetx.LinkWriteCollaborators {
	return crossspacetx.LinkWriteCollaborators{
		LockWriteProjects: lockCrossSpaceLinkWriteProjects,
		RequireWorkItemWriteScope: func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID string) error {
			subject, err := crossSpaceWorkItemActor(actor)
			if err != nil {
				return err
			}
			_, err = projectRevisionForScope(ctx, tx, subject, projectID, applicationScopeWorkItemsWrite, false)
			return err
		},
		RequireWorkItemReadScope: func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor) error {
			subject, err := crossSpaceWorkItemActor(actor)
			if err != nil {
				return err
			}
			return appInstallationAccess(ctx, tx, subject, applicationScopeWorkItemsRead, false)
		},
		ReadProjectConfigRevision: func(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (int64, error) {
			var revision int64
			err := tx.QueryRowContext(ctx, `SELECT COALESCE(current_config_revision, 0)
				FROM projects WHERE tenant_id = $1 AND id = $2`, tenantID, projectID).Scan(&revision)
			return revision, err
		},
		RequireVisibleWorkItem: func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, recordID string) error {
			subject, err := crossSpaceWorkItemActor(actor)
			if err != nil {
				return err
			}
			access, err := loadRecordAccess(ctx, tx, subject, projectID)
			if err != nil {
				return err
			}
			return access.requireRecordVisibility(ctx, recordID, true)
		},
		LoadWritableWorkItem: loadWritableCrossSpaceLinkRecord,
		ResolveWriteView:     resolveCrossSpaceLinkWriteView,
		RequireWorkItemFilter: func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, recordID string, filter *crossspacemodel.CrossSpaceRelatedViewFilter) error {
			subject, err := crossSpaceWorkItemActor(actor)
			if err != nil {
				return err
			}
			access, err := loadRecordWriteAccess(ctx, tx, subject, projectID)
			if err != nil {
				return err
			}
			return requireCrossSpaceRelatedViewFilterMatch(ctx, access, filter, recordID)
		},
		RequireViewWriteFilter: func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, recordID, viewID string, targets []workitembiz.RelatedViewAttachTarget) error {
			subject, err := crossSpaceWorkItemActor(actor)
			if err != nil {
				return err
			}
			return requireCrossSpaceRelatedViewWriteFilter(ctx, tx, subject, projectID, recordID, viewID, targets)
		},
		PlanFieldAdjustment: s.planCrossSpaceLinkFieldAdjustment,
	}
}

func crossSpaceWorkItemActor(actor crossspacemodel.Actor) (workitembiz.Actor, error) {
	subject, bearer, err := actor.Credentials()
	return workitembiz.Actor{Subject: subject, Bearer: bearer, RequestID: actor.RequestID}, err
}

func lockCrossSpaceLinkWriteProjects(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projects []string) (map[string]int64, error) {
	subject, err := crossSpaceWorkItemActor(actor)
	if err != nil {
		return nil, err
	}
	if automationExecutionForActor(ctx, subject) != nil {
		return nil, applicationOperationForbidden()
	}
	if err := lockTenantDirectory(ctx, tx, subject.TenantID(), false); err != nil {
		return nil, err
	}
	projectIDs := slices.Clone(projects)
	slices.Sort(projectIDs)
	if subject.IsApplication() {
		// Lock all projects before scope verification can lock the installation.
		rows, err := tx.QueryContext(ctx, `SELECT p.id FROM projects p JOIN application_project_grants g
			ON (g.tenant_id,g.project_id) = (p.tenant_id,p.id)
			WHERE p.tenant_id = $1 AND p.id = ANY($2::text[]) AND g.installation_id = $3 AND project_scope_is_active(p.tenant_id,p.id)
			ORDER BY p.id COLLATE "C" FOR UPDATE OF p`, subject.TenantID(), projectIDs, subject.InstallationID())
		ids, err := scanRows(rows, err, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return nil, err
		}
		if len(ids) != len(projectIDs) {
			return nil, crossSpaceLinkUnavailable()
		}
	}
	revisions := make(map[string]int64, len(projectIDs))
	for _, id := range projectIDs {
		revision, err := lockProjectWriteRevision(ctx, tx, subject, id, applicationScopeWorkItemsWrite, false)
		if err != nil {
			if subject.IsApplication() && errs.HasCode(err, "project_not_found") {
				err = crossSpaceLinkUnavailable()
			}
			return nil, err
		}
		revisions[id] = revision
	}
	return revisions, nil
}

func loadWritableCrossSpaceLinkRecord(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, recordID string, fresh bool) (crossspacemodel.LinkRecord, error) {
	subject, err := crossSpaceWorkItemActor(actor)
	if err != nil {
		return crossspacemodel.LinkRecord{}, err
	}
	record, err := writableCrossSpaceLinkRecord(ctx, tx, subject, projectID, recordID, fresh)
	return crossSpaceLinkRecordValue(record), err
}

func crossSpaceLinkRecordValue(record crossSpaceLinkRecord) crossspacemodel.LinkRecord {
	return crossspacemodel.LinkRecord{
		CrossSpaceRecordEndpoint: record.CrossSpaceRecordEndpoint, EventValues: record.values, FlowKey: record.flowKey, BusinessLineID: record.businessLineID,
		DraftValues: record.draftValues, DraftPathLinks: record.draftPathLinks, TypeDisabled: record.typeDisabled, Archived: record.archived,
	}
}

func resolveCrossSpaceLinkWriteView(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, recordID string, guard crossspacemodel.CrossSpaceRelatedViewGuard) (crossspacemodel.LinkView, error) {
	subject, err := crossSpaceWorkItemActor(actor)
	if err != nil {
		return crossspacemodel.LinkView{}, err
	}
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, subject, projectID, recordID, true)
	if err != nil {
		return crossspacemodel.LinkView{}, err
	}
	anchor.access.writing = true
	view, err := resolveCrossSpaceRelatedView(ctx, anchor, guard.ViewID, guard.SourceID)
	if err != nil {
		return crossspacemodel.LinkView{}, err
	}
	return crossspacemodel.LinkView{Relation: view.relation, Peer: view.peer, Direction: view.selection.direction, Filter: view.source.CrossSpaceFilter}, view.checkGuard(anchor, guard)
}

func (s *Service) planCrossSpaceLinkFieldAdjustment(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, recordID string, revision int64,
	filter *crossspacemodel.CrossSpaceRelatedViewFilter,
) (crossspacemodel.LinkFieldAdjustment, error) {
	subject, err := crossSpaceWorkItemActor(actor)
	if err != nil {
		return crossspacemodel.LinkFieldAdjustment{}, err
	}
	access, err := loadRecordWriteAccess(ctx, tx, subject, projectID)
	if err != nil {
		return crossspacemodel.LinkFieldAdjustment{}, err
	}
	matches, err := crossSpaceRelatedViewFilterMatches(ctx, access, filter, recordID)
	if err != nil {
		return crossspacemodel.LinkFieldAdjustment{}, err
	}
	item, err := s.planRelatedViewFieldAdjustments(ctx, access, revision, recordID, nil, filter, !matches)
	if err != nil {
		return crossspacemodel.LinkFieldAdjustment{}, err
	}
	return crossspacemodel.LinkFieldAdjustment{
		Item: item,
		Apply: func(ctx context.Context) error {
			return s.writeRelatedViewFieldAdjustments(ctx, access, item, false)
		},
	}, nil
}
