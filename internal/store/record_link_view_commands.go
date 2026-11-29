package store

import (
	"context"
	"database/sql"
	"strconv"
)

type CreateRecordLinkFromViewInput struct {
	ViewID                 string `json:"viewId"`
	SourceID               string `json:"sourceId"`
	RecordID               string `json:"recordId"`
	ExpectedConfigRevision int64  `json:"expectedConfigRevision"`
	ExpectedFormID         string `json:"expectedFormId"`
	ExpectedAnchorRevision int64  `json:"expectedAnchorRevision"`
}

func (s *Store) CreateRecordLinkFromView(ctx context.Context, actor Principal, projectID, anchorID string, input CreateRecordLinkFromViewInput) (Link, error) {
	if !ValidWorkItemID(anchorID) || !ValidWorkItemID(input.RecordID) || anchorID == input.RecordID || input.ViewID == "" ||
		!validRelatedViewSource(input.ViewID, input.SourceID) || !validRecordLinkAnchorGuard(input.ExpectedFormID, input.ExpectedAnchorRevision) {
		return Link{}, invalid("invalid_record_link_view", "请选择关联视图和另一条工作项")
	}
	if input.ExpectedConfigRevision < 1 {
		return Link{}, invalid("invalid_revision", "预期配置修订号须为正整数")
	}
	var link Link
	err := s.writeProject(ctx, actor, projectID, ApplicationScopeWorkItemsWrite, func(tx *sql.Tx, revision int64) error {
		if actor.IsApplication() {
			if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsRead, false); err != nil {
				return err
			}
		}
		if input.ExpectedConfigRevision != revision {
			return conflict("stale_config_revision", "项目配置已更新，请重新打开关联视图")
		}
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, anchorID, true); err != nil {
			return err
		}
		view, err := resolveRecordLinkView(ctx, access, anchorID, revision, input.ViewID, input.SourceID)
		if err != nil {
			return err
		}
		if err := view.checkAnchorGuard(input.ExpectedFormID, input.ExpectedAnchorRevision); err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, input.RecordID, true); err != nil {
			return err
		}
		direction := "forward"
		if view.source.Direction == recordLinkInbound {
			direction = "reverse"
		}
		link = directedInitialLink(view.source.RelationID, direction, anchorID, input.RecordID)
		definition, err := validateLinkDefinition(ctx, access, link, true)
		if err != nil {
			return err
		}
		if err := requireRecordLinkViewMatch(ctx, access, view, input.RecordID); err != nil {
			return err
		}
		if err := requireDeliverableLinkPublication(ctx, access, revision, link); err != nil {
			return err
		}
		return insertRecordLinkWithEvent(ctx, access, link, definition)
	})
	if err != nil {
		return Link{}, err
	}
	return link, nil
}

func validRecordLinkAnchorGuard(formID string, anchorRevision int64) bool {
	return configIdentifier.MatchString(formID) && anchorRevision > 0
}

func (view *recordLinkView) checkAnchorGuard(formID string, anchorRevision int64) error {
	if view.formID != formID || view.anchorRevision != anchorRevision {
		return conflict("stale_record_link_view", "工作项或详情表单已更新，请重新打开关联视图")
	}
	return nil
}

func requireRecordLinkViewMatch(ctx context.Context, access recordAccess, view *recordLinkView, recordID string) error {
	if view.source.Filter == nil {
		return nil
	}
	args := []any{access.actor.TenantID, access.projectID, access.memberID(), access.admin, recordID}
	condition, err := view.filterPredicate(func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	})
	if err != nil {
		return err
	}
	var matches bool
	err = access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $5::uuid)`+condition+`)`, args...).Scan(&matches)
	if err == nil && !matches {
		return conflict("record_link_view_filter_mismatch", "工作项不符合此关联视图的筛选条件，或当前身份无权读取筛选字段")
	}
	return err
}
