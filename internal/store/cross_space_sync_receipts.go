package store

import (
	"context"

	"ones.local/backend/internal/crossspacekit"
)

type CrossSpaceSyncRun = crossspacekit.CrossSpaceSyncRun
type CrossSpaceSyncRunPage = crossspacekit.CrossSpaceSyncRunPage

func (s *Store) ListCrossSpaceSyncRuns(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input RecordPageQuery) (CrossSpaceSyncRunPage, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceSyncRunPage{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.ListCrossSpaceSyncRuns(ctx, crossSpaceActor(actor), spaceID, relationID, direction, crossspacekit.ReceiptPageQuery(input))
}
