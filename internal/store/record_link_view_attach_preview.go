package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
)

var errLocalRelatedViewAttachPreviewComplete = errors.New("local related view attach preview complete")

func (s *Store) PreviewLocalRelatedViewAttach(ctx context.Context, actor Principal, projectID, recordID string,
	guard RecordLinkViewAttachGuard, recordIDs []string) (RelatedViewAttachPreview, error) {
	preview, _, err := s.runLocalRelatedViewAttach(ctx, actor, projectID, recordID, guard, recordIDs, "")
	return preview, err
}

func (s *Store) ConfirmLocalRelatedViewAttach(ctx context.Context, actor Principal, projectID, recordID string,
	guard RecordLinkViewAttachGuard, recordIDs []string, previewHash string) ([]Link, error) {
	ctx = s.withNotificationWriter(ctx)
	if len(previewHash) != sha256.Size*2 {
		return nil, staleRelatedViewAttachPreview()
	}
	_, links, err := s.runLocalRelatedViewAttach(ctx, actor, projectID, recordID, guard, recordIDs, previewHash)
	return links, err
}

func (s *Store) runLocalRelatedViewAttach(ctx context.Context, actor Principal, projectID, anchorID string,
	guard RecordLinkViewAttachGuard, recordIDs []string, previewHash string) (RelatedViewAttachPreview, []Link, error) {
	if err := validateRecordLinkViewAttachRequest(anchorID, guard, recordIDs); err != nil {
		return RelatedViewAttachPreview{}, nil, err
	}
	preview := RelatedViewAttachPreview{Items: make([]RelatedViewAttachPreviewItem, len(recordIDs))}
	links := make([]Link, len(recordIDs))
	err := s.writeProject(ctx, actor, projectID, ApplicationScopeWorkItemsWrite, func(tx *sql.Tx, revision int64) error {
		access, view, err := loadRecordLinkViewAttach(ctx, tx, actor, projectID, anchorID, revision, guard)
		if err != nil {
			return err
		}
		// Resolve the plan against the original records so a prior edit or link
		// cannot grant a later target's permissions in the same command.
		for i, recordID := range recordIDs {
			links[i] = view.link(anchorID, recordID)
			if _, err := authorizeLocalRelatedViewAttach(ctx, access, revision, recordID, links[i]); err != nil {
				return err
			}
			matches, err := recordLinkViewMatches(ctx, access, view, recordID)
			if err != nil {
				return err
			}
			preview.Items[i], err = planRelatedViewFieldAdjustments(ctx, access, revision, recordID, view.source.Filter, nil, !matches)
			if err != nil {
				return err
			}
		}
		preview.PreviewHash = relatedViewAttachPreviewHash(actor, projectID, anchorID, guard, preview.Items)
		if previewHash != "" && previewHash != preview.PreviewHash {
			return staleRelatedViewAttachPreview()
		}
		for _, item := range preview.Items {
			if err := applyRelatedViewFieldAdjustments(ctx, access, item); err != nil {
				return err
			}
		}
		var definition Relation // Every link uses the selected source's relation.
		for i, recordID := range recordIDs {
			definition, err = authorizeLocalRelatedViewAttach(ctx, access, revision, recordID, links[i])
			if err != nil {
				return err
			}
			if err := requireRecordLinkViewMatch(ctx, access, view, recordID); err != nil {
				return err
			}
		}
		for _, link := range links {
			if err := insertRecordLinkWithEvent(ctx, access, link, definition); err != nil {
				return err
			}
		}
		if err := requireLocalRelatedViewWriteFilter(ctx, access, anchorID, revision, guard.ViewID, recordIDs); err != nil {
			return err
		}
		if previewHash == "" {
			return errLocalRelatedViewAttachPreviewComplete
		}
		return nil
	})
	if errors.Is(err, errLocalRelatedViewAttachPreviewComplete) {
		return preview, nil, nil
	}
	if err != nil {
		return RelatedViewAttachPreview{}, nil, err
	}
	return preview, links, nil
}

func authorizeLocalRelatedViewAttach(ctx context.Context, access recordAccess, revision int64, recordID string, link Link) (Relation, error) {
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return Relation{}, err
	}
	definition, err := validateLinkDefinition(ctx, access, link, true)
	if err != nil {
		return Relation{}, err
	}
	if err := requireDeliverableLinkPublication(ctx, access, revision, link); err != nil {
		return Relation{}, err
	}
	return definition, nil
}
