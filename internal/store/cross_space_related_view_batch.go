package store

import "context"

func (s *Store) BatchCreateCrossSpaceLinksFromView(ctx context.Context, actor Principal, anchorProjectID, anchorRecordID string,
	guard CrossSpaceRelatedViewGuard, targets []RelatedViewAttachTarget) ([]CrossSpaceRecordLink, error) {
	if s.crossSpaceConfiguration == nil {
		return nil, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.BatchCreateCrossSpaceLinksFromView(ctx, crossSpaceActor(actor), anchorProjectID, anchorRecordID, guard, targets)
}
