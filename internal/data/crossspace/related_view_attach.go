package crossspace

import (
	"context"
	"crypto/sha256"
	"database/sql"

	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func staleRelatedViewAttachPreview() error {
	return conflict("stale_related_view_attach_preview", "工作项、配置或字段变更预览已更新，请重新预览")
}

func (s *Service) BatchCreateCrossSpaceLinksFromView(ctx context.Context, actor actor, anchorProjectID, anchorRecordID string,
	guard crossspacemodel.CrossSpaceRelatedViewGuard, targets []crossspacebiz.RelatedViewAttachTarget) ([]crossspacebiz.CrossSpaceRecordLink, error) {
	return s.executeCrossSpaceRelatedViewAttach(ctx, actor, anchorProjectID, anchorRecordID, guard, targets, true, nil)
}

func (s *Service) executeCrossSpaceRelatedViewAttach(ctx context.Context, actor actor, anchorProjectID, anchorRecordID string,
	guard crossspacemodel.CrossSpaceRelatedViewGuard, targets []crossspacebiz.RelatedViewAttachTarget, commit bool,
	prepare func(context.Context, *sql.Tx, map[string]int64, crossspacemodel.LinkView) error) ([]crossspacebiz.CrossSpaceRecordLink, error) {
	if !crossspacemodel.ValidIdentifier(anchorProjectID) || !platformid.IsValidUUIDv7(anchorRecordID) {
		return nil, invalid("invalid_cross_space_link", "跨空间关联或工作项标识无效")
	}
	if err := guard.Validate(); err != nil {
		return nil, err
	}
	projects, err := crossSpaceRelatedViewAttachProjects(anchorProjectID, targets)
	if err != nil {
		return nil, err
	}
	ctx = s.transactionContext(ctx)
	transaction, err := platformdb.BeginManaged(ctx, s.db, nil)
	if err != nil {
		return nil, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	revisions, err := s.collaborators.LinkWrite.LockWriteProjects(ctx, tx, actor, projects)
	if err != nil {
		return nil, err
	}
	view, err := s.collaborators.LinkWrite.ResolveWriteView(ctx, tx, actor, anchorProjectID, anchorRecordID, guard)
	if err != nil {
		return nil, err
	}
	if prepare != nil {
		if err := prepare(ctx, tx, revisions, view); err != nil {
			return nil, err
		}
	}
	links := make([]crossspacebiz.CrossSpaceRecordLink, 0, len(targets))
	for _, target := range targets {
		input := crossspacebiz.CreateCrossSpaceRecordLinkInput{RelationID: view.Relation.ID, TargetProjectID: target.ProjectID,
			TargetRecordID: target.RecordID, View: &guard}
		link, err := s.createCrossSpaceRecordLinkInTransaction(ctx, tx, actor, anchorProjectID, anchorRecordID, input, &view, nil)
		if err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	if err := s.collaborators.LinkWrite.RequireViewWriteFilter(ctx, tx, actor, anchorProjectID, anchorRecordID, guard.ViewID, targets); err != nil {
		return nil, err
	}
	if commit {
		if err := transaction.Commit(); err != nil {
			return nil, err
		}
	}
	return links, nil
}

func crossSpaceRelatedViewAttachProjects(anchorProjectID string, targets []crossspacebiz.RelatedViewAttachTarget) ([]string, error) {
	if len(targets) == 0 || len(targets) > crossspacemodel.MaxRelatedViewAttachTargets {
		return nil, invalid("invalid_related_view_attach_targets", "请选择 1 至 20 个跨空间目标工作项")
	}
	projects := []string{anchorProjectID}
	seenProjects := map[string]bool{anchorProjectID: true}
	seenTargets := make(map[crossspacebiz.RelatedViewAttachTarget]bool, len(targets))
	for _, target := range targets {
		if !crossspacemodel.ValidIdentifier(target.ProjectID) || target.ProjectID == anchorProjectID ||
			!platformid.IsValidUUIDv7(target.RecordID) || seenTargets[target] {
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

func (s *Service) PreviewCrossSpaceRelatedViewAttach(ctx context.Context, actor actor, projectID, recordID string,
	guard crossspacemodel.CrossSpaceRelatedViewGuard, targets []crossspacebiz.RelatedViewAttachTarget) (crossspacebiz.RelatedViewAttachPreview, error) {
	preview, _, err := s.adjustCrossSpaceRelatedViewAttach(ctx, actor, projectID, recordID, guard, targets, false, "")
	return preview, err
}

func (s *Service) ConfirmCrossSpaceRelatedViewAttach(ctx context.Context, actor actor, projectID, recordID string,
	guard crossspacemodel.CrossSpaceRelatedViewGuard, targets []crossspacebiz.RelatedViewAttachTarget, previewHash string) ([]crossspacebiz.CrossSpaceRecordLink, error) {
	if len(previewHash) != sha256.Size*2 {
		return nil, staleRelatedViewAttachPreview()
	}
	_, links, err := s.adjustCrossSpaceRelatedViewAttach(ctx, actor, projectID, recordID, guard, targets, true, previewHash)
	return links, err
}

func (s *Service) adjustCrossSpaceRelatedViewAttach(ctx context.Context, actor actor, projectID, recordID string,
	guard crossspacemodel.CrossSpaceRelatedViewGuard, targets []crossspacebiz.RelatedViewAttachTarget, commit bool, expectedHash string) (crossspacebiz.RelatedViewAttachPreview, []crossspacebiz.CrossSpaceRecordLink, error) {
	var preview crossspacebiz.RelatedViewAttachPreview
	links, err := s.executeCrossSpaceRelatedViewAttach(ctx, actor, projectID, recordID, guard, targets, commit,
		func(ctx context.Context, tx *sql.Tx, revisions map[string]int64, view crossspacemodel.LinkView) error {
			relation, err := loadCrossSpaceRelation(ctx, tx, actor.TenantID, view.Relation.ID, true)
			if err != nil {
				return maskCrossSpaceLinkMissing(err)
			}
			if relation.Revision != guard.ExpectedRelationRevision {
				return staleCrossSpaceViewRelation()
			}
			anchor, err := s.collaborators.LinkWrite.LoadWritableWorkItem(ctx, tx, actor, projectID, recordID, false)
			if err != nil {
				return err
			}
			items, peers, err := s.planCrossSpaceViewAttachTargets(ctx, tx, actor, anchor, relation, view, targets, revisions)
			if err != nil {
				return err
			}
			hash := crossspacemodel.RelatedViewAttachPreviewHash(actor, projectID, recordID, guard, items)
			if commit && hash != expectedHash {
				return staleRelatedViewAttachPreview()
			}
			if err := s.applyCrossSpaceViewAttachChanges(ctx, tx, actor, peers); err != nil {
				return err
			}
			preview = crossspacebiz.RelatedViewAttachPreview{PreviewHash: hash, Items: items}
			return nil
		})
	if err != nil {
		return crossspacebiz.RelatedViewAttachPreview{}, nil, err
	}
	return preview, links, nil
}

type crossSpaceViewAttachPeer struct {
	adjustment crossspacemodel.LinkFieldAdjustment
	path       crossSpacePathCheck
}

func (s *Service) planCrossSpaceViewAttachTargets(ctx context.Context, tx *sql.Tx, actor actor, anchor linkRecord, relation crossspacebiz.CrossSpaceRelation,
	view crossspacemodel.LinkView, targets []crossspacebiz.RelatedViewAttachTarget, revisions map[string]int64) ([]RelatedViewAttachPreviewItem, []crossSpaceViewAttachPeer, error) {
	filter := view.Filter
	items := make([]RelatedViewAttachPreviewItem, 0, len(targets))
	peers := make([]crossSpaceViewAttachPeer, 0, len(targets))
	for _, target := range targets {
		counterpart, err := s.collaborators.LinkWrite.LoadWritableWorkItem(ctx, tx, actor, target.ProjectID, target.RecordID, false)
		if err != nil {
			return nil, nil, err
		}
		if !counterpart.Matches(view.Peer) {
			return nil, nil, crossSpaceLinkUnavailable()
		}
		path, err := crossSpaceViewAttachTargetPath(anchor, counterpart, relation)
		if err != nil {
			return nil, nil, err
		}
		if err := s.requireCrossSpaceViewAttachTargetScope(ctx, tx, actor, path); err != nil {
			return nil, nil, err
		}
		adjustment, err := s.collaborators.LinkWrite.PlanFieldAdjustment(ctx, tx, actor, target.ProjectID, target.RecordID, revisions[target.ProjectID], filter)
		if err != nil {
			return nil, nil, err
		}
		items = append(items, adjustment.Item)
		peers = append(peers, crossSpaceViewAttachPeer{adjustment: adjustment, path: path})
	}
	return items, peers, nil
}

func crossSpaceViewAttachTargetPath(anchor, counterpart linkRecord, relation crossspacebiz.CrossSpaceRelation) (crossSpacePathCheck, error) {
	if relation.State != crossSpaceRelationActive || anchor.TypeDisabled || counterpart.TypeDisabled {
		return crossSpacePathCheck{}, crossSpaceLinkUnavailable()
	}
	source, target, _, err := resolveCrossSpaceLinkEndpoints(anchor, counterpart, relation)
	if err != nil {
		return crossSpacePathCheck{}, err
	}
	return crossSpacePathCheck{relationID: relation.ID, source: source, target: target}, nil
}

func (s *Service) requireCrossSpaceViewAttachTargetScope(ctx context.Context, tx *sql.Tx, actor actor, path crossSpacePathCheck) error {
	if err := requireCrossSpaceCandidateScopes(ctx, tx, actor.TenantID, path.relationID, path.source, path.target, false); err != nil {
		return err
	}
	return s.requireCrossSpacePath(ctx, tx, actor, path)
}

func (s *Service) applyCrossSpaceViewAttachChanges(ctx context.Context, tx *sql.Tx, actor actor, peers []crossSpaceViewAttachPeer) error {
	changed := false
	for _, peer := range peers {
		if len(peer.adjustment.Item.Changes) == 0 {
			continue
		}
		if err := peer.adjustment.Apply(ctx); err != nil {
			return err
		}
		changed = true
	}
	if changed {
		for _, peer := range peers {
			if err := s.requireCrossSpaceViewAttachTargetScope(ctx, tx, actor, peer.path); err != nil {
				return err
			}
		}
	}
	return nil
}
