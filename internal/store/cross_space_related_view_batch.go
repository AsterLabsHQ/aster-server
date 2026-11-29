package store

import (
	"context"
	"database/sql"
)

func (s *Store) BatchCreateCrossSpaceLinksFromView(ctx context.Context, actor Principal, anchorProjectID, anchorRecordID string,
	guard CrossSpaceRelatedViewGuard, targets []RelatedViewAttachTarget) ([]CrossSpaceRecordLink, error) {
	return s.executeCrossSpaceRelatedViewAttach(ctx, actor, anchorProjectID, anchorRecordID, guard, targets, true, nil)
}

func (s *Store) executeCrossSpaceRelatedViewAttach(ctx context.Context, actor Principal, anchorProjectID, anchorRecordID string,
	guard CrossSpaceRelatedViewGuard, targets []RelatedViewAttachTarget, commit bool,
	prepare func(*sql.Tx, map[string]int64, crossSpaceResolvedRelatedView) error) ([]CrossSpaceRecordLink, error) {
	if !configIdentifier.MatchString(anchorProjectID) || !ValidWorkItemID(anchorRecordID) {
		return nil, invalid("invalid_cross_space_link", "跨空间关联或工作项标识无效")
	}
	if err := guard.Validate(); err != nil {
		return nil, err
	}
	projects, err := crossSpaceRelatedViewAttachProjects(anchorProjectID, targets)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	revisions, err := lockCrossSpaceLinkWriteProjects(ctx, tx, actor, projects)
	if err != nil {
		return nil, err
	}
	view, err := resolveCrossSpaceLinkWriteView(ctx, tx, actor, anchorProjectID, anchorRecordID, guard)
	if err != nil {
		return nil, err
	}
	if prepare != nil {
		if err := prepare(tx, revisions, view); err != nil {
			return nil, err
		}
	}
	links := make([]CrossSpaceRecordLink, 0, len(targets))
	for _, target := range targets {
		input := CreateCrossSpaceRecordLinkInput{RelationID: view.selection.relationID, TargetProjectID: target.ProjectID,
			TargetRecordID: target.RecordID, View: &guard, resolvedView: &view}
		link, err := createCrossSpaceRecordLinkInTransaction(ctx, tx, actor, anchorProjectID, anchorRecordID, input, nil)
		if err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	if err := requireCrossSpaceRelatedViewWriteFilter(ctx, tx, actor, anchorProjectID, anchorRecordID, guard.ViewID, targets); err != nil {
		return nil, err
	}
	if commit {
		if err := tx.Commit(); err != nil {
			return nil, err
		}
	}
	return links, nil
}

func crossSpaceRelatedViewAttachProjects(anchorProjectID string, targets []RelatedViewAttachTarget) ([]string, error) {
	if len(targets) == 0 || len(targets) > MaxRelatedViewAttachTargets {
		return nil, invalid("invalid_related_view_attach_targets", "请选择 1 至 20 个跨空间目标工作项")
	}
	projects := []string{anchorProjectID}
	seenProjects := map[string]bool{anchorProjectID: true}
	seenTargets := make(map[RelatedViewAttachTarget]bool, len(targets))
	for _, target := range targets {
		if !configIdentifier.MatchString(target.ProjectID) || target.ProjectID == anchorProjectID ||
			!ValidWorkItemID(target.RecordID) || seenTargets[target] {
			return nil, invalid("invalid_related_view_attach_targets", "跨空间目标工作项须有效且不能重复")
		}
		seenTargets[target] = true
		if !seenProjects[target.ProjectID] {
			seenProjects[target.ProjectID] = true
			projects = append(projects, target.ProjectID)
		}
	}
	return projects, nil
}
