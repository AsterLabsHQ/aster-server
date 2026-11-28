package store

import (
	"cmp"
	"context"
	"slices"
)

func normalizeCreateRecordInitialLinks(links []CreateRecordInitialLink) ([]CreateRecordInitialLink, error) {
	if len(links) == 0 {
		return nil, nil
	}
	if len(links) > 40 {
		return nil, invalid("invalid_record_initial_links", "创建工作项时最多可以建立 40 条关联")
	}
	links = slices.Clone(links)
	seen := make(map[CreateRecordInitialLink]bool, len(links))
	for _, link := range links {
		if !configIdentifier.MatchString(link.RelationID) || !configIdentifier.MatchString(link.RecordID) ||
			(link.Direction != "forward" && link.Direction != "reverse") || seen[link] {
			return nil, invalid("invalid_record_initial_links", "创建时关联须提供有效的关系、方向和已有工作项，且不得重复")
		}
		seen[link] = true
	}
	slices.SortFunc(links, func(a, b CreateRecordInitialLink) int {
		return cmp.Or(cmp.Compare(a.RelationID, b.RelationID), cmp.Compare(a.Direction, b.Direction), cmp.Compare(a.RecordID, b.RecordID))
	})
	return links, nil
}

func createInitialRecordLinks(ctx context.Context, access recordAccess, recordID string, requested []CreateRecordInitialLink) ([]Link, error) {
	if len(requested) == 0 {
		return nil, nil
	}
	links := make([]Link, 0, len(requested))
	for _, item := range requested {
		links = append(links, directedInitialLink(item.RelationID, item.Direction, recordID, item.RecordID))
	}
	return insertInitialRecordLinks(ctx, access, links, map[string]struct{}{recordID: {}})
}

func directedInitialLink(relationID, direction, recordID, peerID string) Link {
	if direction == "reverse" {
		recordID, peerID = peerID, recordID
	}
	return Link{RelationID: relationID, SourceID: recordID, TargetID: peerID}
}

func insertInitialRecordLinks(ctx context.Context, access recordAccess, links []Link, newRecords map[string]struct{}) ([]Link, error) {
	type validatedLink struct {
		link       Link
		definition Relation
	}
	pending := make([]validatedLink, 0, len(links))
	checkedRecords := make(map[string]bool)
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
		pending = append(pending, validatedLink{link: link, definition: definition})
	}
	inserted := make([]Link, 0, len(pending))
	for _, item := range pending {
		created, err := insertRecordLink(ctx, access, item.link, item.definition)
		if err != nil {
			return nil, err
		}
		if created {
			inserted = append(inserted, item.link)
		}
	}
	return inserted, nil
}
