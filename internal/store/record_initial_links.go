package store

import (
	"context"

	"ones.local/backend/internal/workitemkit"
)

func directedInitialLink(relationID, direction, recordID, peerID string) Link {
	if direction == "reverse" {
		recordID, peerID = peerID, recordID
	}
	return Link{RelationID: relationID, SourceID: recordID, TargetID: peerID}
}

func insertInitialRecordLinks(ctx context.Context, access recordAccess, links []Link, newRecords map[string]struct{}, newParentID string, publicationRevision int64) ([]Link, error) {
	type validatedLink struct {
		link       Link
		definition Relation
	}
	pending := make([]validatedLink, 0, len(links))
	checkedRecords := make(map[string]bool)
	hasHierarchy, allHierarchyEndpointsNew := false, true
	// Check all existing endpoints before creating an edge that could change access.
	for _, link := range links {
		for _, id := range [...]string{link.SourceID, link.TargetID} {
			if _, staged := newRecords[id]; staged || checkedRecords[id] {
				continue
			}
			if err := access.requireRecordVisibility(ctx, id, true); err != nil {
				return nil, err
			}
			checkedRecords[id] = true
		}
		definition, err := validateLinkDefinition(ctx, access, link, true)
		if err != nil {
			return nil, err
		}
		if publicationRevision > 0 {
			if err := requireDeliverableLinkPublication(ctx, access, publicationRevision, link); err != nil {
				return nil, err
			}
		}
		pending = append(pending, validatedLink{link: link, definition: definition})
		if definition.Hierarchy {
			hasHierarchy = true
			_, sourceNew := newRecords[link.SourceID]
			_, targetNew := newRecords[link.TargetID]
			allHierarchyEndpointsNew = allHierarchyEndpointsNew && sourceNew && targetNew
		}
	}
	if hasHierarchy && !access.admin {
		if err := requireLinkReplayRead(ctx, access); err != nil {
			return nil, err
		}
	}
	inserted := make([]Link, 0, len(pending))
	for _, item := range pending {
		_, sourceNew := newRecords[item.link.SourceID]
		_, targetNew := newRecords[item.link.TargetID]
		capacity := workitemkit.LinkCapacity{
			SourceKnown: sourceNew || item.link.SourceID == newParentID,
			TargetKnown: targetNew || item.link.TargetID == newParentID,
		}
		capacity.HierarchyKnown = allHierarchyEndpointsNew
		created, err := insertRecordLink(ctx, access, item.link, item.definition, capacity)
		if err != nil {
			return nil, err
		}
		if created {
			inserted = append(inserted, item.link)
		}
	}
	return inserted, nil
}
