package store

import (
	"context"
	"database/sql"
	"slices"
	"strconv"

	"ones.local/backend/internal/authzsql"
)

type RecordLinkViewAttachGuard struct {
	ViewID                 string           `json:"viewId"`
	SourceID               string           `json:"sourceId"`
	ExpectedConfigRevision int64            `json:"expectedConfigRevision"`
	ExpectedFormID         string           `json:"expectedFormId"`
	ExpectedAnchorRevision WorkItemRevision `json:"expectedAnchorRevision"`
}

type CreateRecordLinkFromViewInput struct {
	ViewID                 string           `json:"viewId"`
	SourceID               string           `json:"sourceId"`
	RecordID               string           `json:"recordId"`
	ExpectedConfigRevision int64            `json:"expectedConfigRevision"`
	ExpectedFormID         string           `json:"expectedFormId"`
	ExpectedAnchorRevision WorkItemRevision `json:"expectedAnchorRevision"`
}

func (s *Store) CreateRecordLinkFromView(ctx context.Context, actor Principal, projectID, anchorID string, input CreateRecordLinkFromViewInput) (Link, error) {
	guard := RecordLinkViewAttachGuard{ViewID: input.ViewID, SourceID: input.SourceID, ExpectedConfigRevision: input.ExpectedConfigRevision,
		ExpectedFormID: input.ExpectedFormID, ExpectedAnchorRevision: input.ExpectedAnchorRevision}
	links, err := s.BatchCreateRecordLinksFromView(ctx, actor, projectID, anchorID, guard, []string{input.RecordID})
	if err != nil {
		return Link{}, err
	}
	return links[0], nil
}

func (s *Store) BatchCreateRecordLinksFromView(ctx context.Context, actor Principal, projectID, anchorID string,
	guard RecordLinkViewAttachGuard, recordIDs []string) ([]Link, error) {
	ctx = s.withNotificationWriter(ctx)
	if err := validateRecordLinkViewAttachRequest(anchorID, guard, recordIDs); err != nil {
		return nil, err
	}
	links := make([]Link, len(recordIDs))
	err := s.writeProject(ctx, actor, projectID, ApplicationScopeWorkItemsWrite, func(tx *sql.Tx, revision int64) error {
		access, view, err := loadRecordLinkViewAttach(ctx, tx, actor, projectID, anchorID, revision, guard)
		if err != nil {
			return err
		}
		// All targets use the selected relation. Check permissions before any new
		// link can change record visibility for another target in the selection.
		var definition Relation
		for i, recordID := range recordIDs {
			if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
				return err
			}
			link := view.link(anchorID, recordID)
			definition, err = validateLinkDefinition(ctx, access, link, true)
			if err != nil {
				return err
			}
			if err := requireRecordLinkViewMatch(ctx, access, view, recordID); err != nil {
				return err
			}
			if err := requireDeliverableLinkPublication(ctx, access, revision, link); err != nil {
				return err
			}
			links[i] = link
		}
		for _, link := range links {
			if err := insertRecordLinkWithEvent(ctx, access, link, definition); err != nil {
				return err
			}
		}
		return requireLocalRelatedViewWriteFilter(ctx, access, anchorID, revision, guard.ViewID, recordIDs)
	})
	if err != nil {
		return nil, err
	}
	return links, nil
}

func validateRecordLinkViewAttachRequest(anchorID string, guard RecordLinkViewAttachGuard, recordIDs []string) error {
	if !ValidWorkItemID(anchorID) || len(recordIDs) == 0 || !validRecordIDs(recordIDs, MaxRelatedViewAttachTargets) ||
		slices.Contains(recordIDs, anchorID) || guard.ViewID == "" || !validRelatedViewSource(guard.ViewID, guard.SourceID) ||
		!validRecordLinkAnchorGuard(guard.ExpectedFormID, guard.ExpectedAnchorRevision) {
		return invalid("invalid_record_link_view", "请选择关联视图和另一条工作项")
	}
	if guard.ExpectedConfigRevision < 1 {
		return invalid("invalid_revision", "预期配置修订号须为正整数")
	}
	return nil
}

func loadRecordLinkViewAttach(ctx context.Context, tx *sql.Tx, actor Principal, projectID, anchorID string,
	revision int64, guard RecordLinkViewAttachGuard) (recordAccess, *recordLinkView, error) {
	if actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsRead, false); err != nil {
			return recordAccess{}, nil, err
		}
	}
	if guard.ExpectedConfigRevision != revision {
		return recordAccess{}, nil, conflict("stale_config_revision", "项目配置已更新，请重新打开关联视图")
	}
	access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
	if err != nil {
		return recordAccess{}, nil, err
	}
	if err := access.requireRecordVisibility(ctx, anchorID, true); err != nil {
		return recordAccess{}, nil, err
	}
	view, err := resolveRecordLinkView(ctx, access, anchorID, revision, guard.ViewID, guard.SourceID)
	if err != nil {
		return recordAccess{}, nil, err
	}
	if err := view.checkAnchorGuard(guard.ExpectedFormID, guard.ExpectedAnchorRevision); err != nil {
		return recordAccess{}, nil, err
	}
	return access, view, nil
}

func (view *recordLinkView) link(anchorID, recordID string) Link {
	direction := "forward"
	if view.source.Direction == recordLinkInbound {
		direction = "reverse"
	}
	return directedInitialLink(view.source.RelationID, direction, anchorID, recordID)
}

func validRecordLinkAnchorGuard(formID string, anchorRevision WorkItemRevision) bool {
	return configIdentifier.MatchString(formID) && anchorRevision.Valid()
}

func (view *recordLinkView) checkAnchorGuard(formID string, anchorRevision WorkItemRevision) error {
	if view.formID != formID || view.anchorRevision != anchorRevision {
		return conflict("stale_record_link_view", "工作项或详情表单已更新，请重新打开关联视图")
	}
	return nil
}

func requireRecordLinkViewMatch(ctx context.Context, access recordAccess, view *recordLinkView, recordID string) error {
	matches, err := recordLinkViewMatches(ctx, access, view, recordID)
	if err == nil && !matches {
		return conflict("record_link_view_filter_mismatch", "工作项不符合此关联视图的筛选条件，或当前身份无权读取筛选字段")
	}
	return err
}

func recordLinkViewMatches(ctx context.Context, access recordAccess, view *recordLinkView, recordID string) (bool, error) {
	if err := requireRecordLinkViewWorkflow(ctx, access, view, recordID); err != nil {
		return false, err
	}
	if view.source.Filter == nil {
		return true, nil
	}
	args := []any{access.actor.TenantID, access.projectID, access.memberID(), access.admin, recordID}
	condition, err := view.fieldFilterPredicateWithReadAccess(func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}, authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4)))
	if err != nil {
		return false, err
	}
	var matches bool
	err = access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $5::uuid)
		AND $3::text IS NOT NULL AND $4::boolean IS NOT NULL`+condition+`)`, args...).Scan(&matches)
	return matches, err
}

func requireRecordLinkViewWorkflow(ctx context.Context, access recordAccess, view *recordLinkView, recordID string) error {
	if len(view.source.WorkflowIDs) == 0 {
		return nil
	}
	args := []any{access.actor.TenantID, access.projectID, recordID}
	clause := view.workflowPredicate(func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	})
	var matches bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3::uuid)`+clause+`)`, args...).Scan(&matches)
	if err == nil && !matches {
		return conflict("record_link_view_workflow_mismatch", "工作项的工作流不属于此关联来源的范围")
	}
	return err
}
