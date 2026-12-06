package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
)

func (s *Store) PreviewCrossSpaceRelatedViewAttach(ctx context.Context, actor Principal, projectID, recordID string,
	guard CrossSpaceRelatedViewGuard, targets []RelatedViewAttachTarget) (RelatedViewAttachPreview, error) {
	preview, _, err := s.adjustCrossSpaceRelatedViewAttach(ctx, actor, projectID, recordID, guard, targets, false, "")
	return preview, err
}

func (s *Store) ConfirmCrossSpaceRelatedViewAttach(ctx context.Context, actor Principal, projectID, recordID string,
	guard CrossSpaceRelatedViewGuard, targets []RelatedViewAttachTarget, previewHash string) ([]CrossSpaceRecordLink, error) {
	ctx = s.withNotificationWriter(ctx)
	if len(previewHash) != sha256.Size*2 {
		return nil, staleRelatedViewAttachPreview()
	}
	_, links, err := s.adjustCrossSpaceRelatedViewAttach(ctx, actor, projectID, recordID, guard, targets, true, previewHash)
	return links, err
}

func (s *Store) adjustCrossSpaceRelatedViewAttach(ctx context.Context, actor Principal, projectID, recordID string,
	guard CrossSpaceRelatedViewGuard, targets []RelatedViewAttachTarget, commit bool, expectedHash string) (RelatedViewAttachPreview, []CrossSpaceRecordLink, error) {
	var preview RelatedViewAttachPreview
	links, err := s.executeCrossSpaceRelatedViewAttach(ctx, actor, projectID, recordID, guard, targets, commit,
		func(tx *sql.Tx, revisions map[string]int64, view crossSpaceResolvedRelatedView) error {
			relation, err := loadCrossSpaceRelation(ctx, tx, actor.TenantID, view.selection.relationID, true)
			if err != nil {
				return maskCrossSpaceLinkMissing(err)
			}
			if relation.Revision != guard.ExpectedRelationRevision {
				return staleCrossSpaceViewRelation()
			}
			anchor, err := writableCrossSpaceLinkRecord(ctx, tx, actor, projectID, recordID, false)
			if err != nil {
				return err
			}
			items, peers, err := planCrossSpaceViewAttachTargets(ctx, tx, actor, anchor, relation, view, targets, revisions)
			if err != nil {
				return err
			}
			hash := relatedViewAttachPreviewHash(actor, projectID, recordID, guard, items)
			if commit && hash != expectedHash {
				return staleRelatedViewAttachPreview()
			}
			if err := applyCrossSpaceViewAttachChanges(ctx, peers, items); err != nil {
				return err
			}
			preview = RelatedViewAttachPreview{PreviewHash: hash, Items: items}
			return nil
		})
	if err != nil {
		return RelatedViewAttachPreview{}, nil, err
	}
	return preview, links, nil
}

type crossSpaceViewAttachPeer struct {
	access recordAccess
	path   crossSpacePathCheck
}

func planCrossSpaceViewAttachTargets(ctx context.Context, tx *sql.Tx, actor Principal, anchor crossSpaceLinkRecord, relation CrossSpaceRelation,
	view crossSpaceResolvedRelatedView, targets []RelatedViewAttachTarget, revisions map[string]int64) ([]RelatedViewAttachPreviewItem, []crossSpaceViewAttachPeer, error) {
	filter := view.source.CrossSpaceFilter
	items := make([]RelatedViewAttachPreviewItem, 0, len(targets))
	peers := make([]crossSpaceViewAttachPeer, 0, len(targets))
	for _, target := range targets {
		counterpart, err := writableCrossSpaceLinkRecord(ctx, tx, actor, target.ProjectID, target.RecordID, false)
		if err != nil {
			return nil, nil, err
		}
		if !counterpart.matches(view.peer) {
			return nil, nil, crossSpaceLinkUnavailable()
		}
		path, err := crossSpaceViewAttachTargetPath(anchor, counterpart, relation)
		if err != nil {
			return nil, nil, err
		}
		if err := requireCrossSpaceViewAttachTargetScope(ctx, tx, actor, path); err != nil {
			return nil, nil, err
		}
		access, err := loadRecordWriteAccess(ctx, tx, actor, target.ProjectID)
		if err != nil {
			return nil, nil, err
		}
		matches, err := crossSpaceRelatedViewFilterMatches(ctx, access, filter, target.RecordID)
		if err != nil {
			return nil, nil, err
		}
		item, err := planRelatedViewFieldAdjustments(ctx, access, revisions[target.ProjectID], target.RecordID, nil, filter, !matches)
		if err != nil {
			return nil, nil, err
		}
		items = append(items, item)
		peers = append(peers, crossSpaceViewAttachPeer{access: access, path: path})
	}
	return items, peers, nil
}

func crossSpaceViewAttachTargetPath(anchor, counterpart crossSpaceLinkRecord, relation CrossSpaceRelation) (crossSpacePathCheck, error) {
	if relation.State != crossSpaceRelationActive || anchor.typeDisabled || counterpart.typeDisabled {
		return crossSpacePathCheck{}, crossSpaceLinkUnavailable()
	}
	source, target, _, err := resolveCrossSpaceLinkEndpoints(anchor, counterpart, relation)
	if err != nil {
		return crossSpacePathCheck{}, err
	}
	return crossSpacePathCheck{relationID: relation.ID, source: source, target: target}, nil
}

func requireCrossSpaceViewAttachTargetScope(ctx context.Context, tx *sql.Tx, actor Principal, path crossSpacePathCheck) error {
	if err := requireCrossSpaceCandidateScopes(ctx, tx, actor.TenantID, path.relationID, path.source, path.target, false); err != nil {
		return err
	}
	return path.require(ctx, tx, actor)
}

func applyCrossSpaceViewAttachChanges(ctx context.Context, peers []crossSpaceViewAttachPeer, items []RelatedViewAttachPreviewItem) error {
	changed := false
	for i, item := range items {
		if len(item.Changes) == 0 {
			continue
		}
		if err := applyRelatedViewFieldAdjustments(ctx, peers[i].access, item); err != nil {
			return err
		}
		changed = true
	}
	if changed {
		for _, peer := range peers {
			if err := requireCrossSpaceViewAttachTargetScope(ctx, peer.access.tx, peer.access.actor, peer.path); err != nil {
				return err
			}
		}
	}
	return nil
}
