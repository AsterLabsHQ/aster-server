package workitem

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/platform/validate"
)

// RelatedViewSettingsCommands uses the current anchor and discoverable columns
// to authorize settings maintained by the views domain.
func RelatedViewSettingsCommands() viewscontract.RelatedViewSettingsCollaborators {
	return viewscontract.RelatedViewSettingsCollaborators{
		NormalizeOperations: func(input viewscontract.RecordRelatedViewOperations) (viewscontract.RecordRelatedViewOperations, error) {
			return normalizeRecordRelatedViewOperations(RecordRelatedViewQuery{
				Filter: input.Filter, SortColumnID: input.SortColumnID, SortDirection: input.SortDirection, GroupColumnID: input.GroupColumnID,
			})
		},
		AuthorizeRead: func(ctx context.Context, tx *sql.Tx, actor viewscontract.Actor, projectID, recordID, viewID string) (viewscontract.RelatedViewSettingsContext, error) {
			anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, relatedViewSettingsActor(actor), projectID, recordID)
			if err != nil {
				return viewscontract.RelatedViewSettingsContext{}, err
			}
			return loadRelatedViewSettingsAuthority(ctx, anchor, viewID, "", false)
		},
		AuthorizeWrite: func(ctx context.Context, tx *sql.Tx, actor viewscontract.Actor, projectID, recordID, viewID string, expectedRevision int64, expectedFormID string) (viewscontract.RelatedViewSettingsContext, error) {
			subject := relatedViewSettingsActor(actor)
			revision, role, err := projectRoleAccess(ctx, tx, subject, projectID, true)
			if err != nil {
				return viewscontract.RelatedViewSettingsContext{}, err
			}
			access := newRecordAccess(tx, subject, projectID)
			access.admin, access.writing = role == "admin", true
			if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
				return viewscontract.RelatedViewSettingsContext{}, err
			}
			if expectedRevision != revision {
				return viewscontract.RelatedViewSettingsContext{}, conflict("stale_config_revision", "项目配置已更新，请重新打开关联视图")
			}
			record, err := loadCrossSpaceLinkRecord(ctx, tx, actor.TenantID(), projectID, recordID)
			if err != nil {
				return viewscontract.RelatedViewSettingsContext{}, err
			}
			anchor := crossSpaceLinkReadAnchor{crossSpaceLinkRecord: record, access: access, configRevision: revision}
			return loadRelatedViewSettingsAuthority(ctx, anchor, viewID, expectedFormID, true)
		},
	}
}

func relatedViewSettingsActor(actor viewscontract.Actor) Actor {
	return Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}
}

func loadRelatedViewSettingsAuthority(ctx context.Context, anchor crossSpaceLinkReadAnchor, viewID, expectedFormID string, write bool) (viewscontract.RelatedViewSettingsContext, error) {
	view, err := findConfiguredDetailLinkView(ctx, anchor.access, anchor.ID, anchor.configRevision, viewID)
	if err != nil {
		return viewscontract.RelatedViewSettingsContext{}, err
	}
	if write && view.formID != expectedFormID {
		return viewscontract.RelatedViewSettingsContext{}, conflict("stale_related_view_settings", "详情表单或关联视图设置已更改，请重新加载")
	}
	allowed, err := allowsRelatedViewSettingsEdit(ctx, anchor, view)
	if err != nil {
		return viewscontract.RelatedViewSettingsContext{}, err
	}
	if write && !allowed {
		return viewscontract.RelatedViewSettingsContext{}, forbidden("related_view_settings_forbidden", "当前成员无权修改此关联视图的设置")
	}
	return viewscontract.RelatedViewSettingsContext{
		CurrentChoices: view.currentChoices,
		ViewID:         view.definition.ID, FormID: view.formID, ConfigRevision: anchor.configRevision,
		HasCollaboratorsPolicy: view.definition.Collaborators != nil, CanEdit: allowed,
		ValidateOperations: func(ctx context.Context, operations viewscontract.RecordRelatedViewOperations) error {
			if !operations.Active() {
				return nil
			}
			sources, _, err := resolveDetailRelatedSources(ctx, anchor, view)
			if err != nil {
				return err
			}
			available, err := discoverRelatedViewOperationColumnsStatic(ctx, anchor, sources, view.definition.Columns)
			if err != nil {
				return err
			}
			columns, err := recordRelatedViewOperationsColumns(operations, available)
			if err != nil || operations.Filter == nil {
				return err
			}
			byID := validate.IndexBy(columns, func(column relatedViewOperationColumn) string { return column.id })
			_, err = compileMappedFilterNodes(operations.Filter, byID)
			return err
		},
	}, nil
}

func allowsRelatedViewSettingsEdit(ctx context.Context, anchor crossSpaceLinkReadAnchor, view configuredDetailLinkView) (bool, error) {
	rule := view.definition.Collaborators
	switch {
	case rule == nil:
		return false, nil
	case anchor.access.admin || rule.AnyMember:
		return true, nil
	case !rule.Creator && len(rule.RoleIDs) == 0:
		return false, nil
	}
	access := anchor.access
	var allowed bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		AND (($5 AND r.created_by_member_id=$4) OR EXISTS (
			SELECT 1 FROM record_role_assignments a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.member_id)=(r.tenant_id,r.project_id,r.id,$4)
			AND a.role_id=ANY($6::text[]) AND NOT COALESCE(r.inactive_role_ids ? a.role_id,false)
		)))`, access.actor.TenantID(), anchor.ProjectID, anchor.ID, access.memberID(), rule.Creator, rule.RoleIDs).Scan(&allowed)
	return allowed, err
}
