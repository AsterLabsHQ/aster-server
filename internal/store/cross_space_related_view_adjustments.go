package store

import "context"

func (s *Store) PreviewCrossSpaceRelatedViewAttach(ctx context.Context, actor Principal, projectID, recordID string,
	guard CrossSpaceRelatedViewGuard, targets []RelatedViewAttachTarget) (RelatedViewAttachPreview, error) {
	if s.crossSpaceConfiguration == nil {
		return RelatedViewAttachPreview{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.PreviewCrossSpaceRelatedViewAttach(ctx, crossSpaceActor(actor), projectID, recordID, guard, targets)
}

func (s *Store) ConfirmCrossSpaceRelatedViewAttach(ctx context.Context, actor Principal, projectID, recordID string,
	guard CrossSpaceRelatedViewGuard, targets []RelatedViewAttachTarget, previewHash string) ([]CrossSpaceRecordLink, error) {
	if s.crossSpaceConfiguration == nil {
		return nil, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.ConfirmCrossSpaceRelatedViewAttach(ctx, crossSpaceActor(actor), projectID, recordID, guard, targets, previewHash)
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
