package workitem

import (
	"cmp"
	"context"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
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
		key := CreateRecordInitialLink{RelationID: link.RelationID, Direction: link.Direction, RecordID: link.RecordID}
		if !workitembiz.ConfigIdentifier.MatchString(link.RelationID) || !workitembiz.ConfigIdentifier.MatchString(link.RecordID) ||
			(link.Direction != "forward" && link.Direction != "reverse") ||
			!validRelatedViewSource(link.ViewID, link.SourceID) || seen[key] {
			return nil, invalid("invalid_record_initial_links", "创建时关联须提供有效的关系、方向和已有工作项，且不得重复")
		}
		if link.ViewID != "" {
			if !validRecordLinkAnchorGuard(link.ExpectedFormID, link.ExpectedAnchorRevision) {
				return nil, invalid("invalid_record_initial_links", "从关联视图创建工作项须指定预期详情表单和关联工作项修订号")
			}
		} else if link.ExpectedFormID != "" || link.ExpectedAnchorRevision != "" {
			return nil, invalid("invalid_record_initial_links", "直接关联不得指定关联视图保护条件")
		}
		seen[key] = true
	}
	slices.SortFunc(links, func(a, b CreateRecordInitialLink) int {
		return cmp.Or(cmp.Compare(a.RelationID, b.RelationID), cmp.Compare(a.Direction, b.Direction), cmp.Compare(a.RecordID, b.RecordID))
	})
	return links, nil
}

func (s *Service) createInitialRecordLinks(ctx context.Context, access recordAccess, revision int64, recordID string, requested []CreateRecordInitialLink) ([]workitembiz.Link, error) {
	if len(requested) == 0 {
		return nil, nil
	}
	links := make([]workitembiz.Link, 0, len(requested))
	type viewScope struct {
		anchorID string
		viewID   string
	}
	type guardedLink struct {
		scope viewScope
		view  *recordLinkView
	}
	var guarded []guardedLink
	for _, item := range requested {
		link := directedInitialLink(item.RelationID, item.Direction, recordID, item.RecordID)
		links = append(links, link)
		if item.ViewID == "" {
			continue
		}
		if err := access.requireRecordVisibility(ctx, item.RecordID, true); err != nil {
			return nil, err
		}
		view, err := resolveRecordLinkView(ctx, access, item.RecordID, revision, item.ViewID, item.SourceID, false)
		if err != nil {
			return nil, err
		}
		if err := view.checkAnchorGuard(item.ExpectedFormID, item.ExpectedAnchorRevision); err != nil {
			return nil, err
		}
		if view.source.RelationID != item.RelationID ||
			(view.source.Direction == recordLinkOutbound) != (item.Direction == "reverse") {
			return nil, conflict("record_link_view_changed", "关联视图的关系或方向已更改，请重新打开视图")
		}
		guarded = append(guarded, guardedLink{scope: viewScope{anchorID: item.RecordID, viewID: item.ViewID}, view: view})
	}
	inserted, err := s.insertInitialRecordLinks(ctx, access, links, map[string]struct{}{recordID: {}}, "", revision)
	if err != nil {
		return nil, err
	}
	for _, item := range guarded {
		if err := requireRecordLinkViewMatch(ctx, access, item.view, recordID); err != nil {
			return nil, err
		}
	}
	checked := make(map[viewScope]bool, len(guarded))
	for _, item := range guarded {
		scope := item.scope
		if checked[scope] {
			continue
		}
		if err := requireLocalRelatedViewWriteFilter(ctx, access, scope.anchorID, revision, scope.viewID, []string{recordID}); err != nil {
			return nil, err
		}
		checked[scope] = true
	}
	return inserted, nil
}

func (s *Service) insertInitialRecordLinks(ctx context.Context, access recordAccess, links []workitembiz.Link, newRecords map[string]struct{}, newParentID string, publicationRevision int64) ([]workitembiz.Link, error) {
	type validatedLink struct {
		link       workitembiz.Link
		definition configmodel.Relation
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
			if err := s.requireDeliverableLinkPublication(ctx, access, publicationRevision, link); err != nil {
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
	inserted := make([]workitembiz.Link, 0, len(pending))
	for _, item := range pending {
		_, sourceNew := newRecords[item.link.SourceID]
		_, targetNew := newRecords[item.link.TargetID]
		capacity := workitemmodel.LinkCapacity{
			SourceKnown:    sourceNew || item.link.SourceID == newParentID,
			TargetKnown:    targetNew || item.link.TargetID == newParentID,
			HierarchyKnown: allHierarchyEndpointsNew,
		}
		created, err := insertRecordLink(ctx, access, item.link, item.definition, capacity, func(ctx context.Context) error {
			return requireLinkReplayRead(ctx, access)
		})
		if err != nil {
			return nil, err
		}
		if created {
			inserted = append(inserted, item.link)
		}
	}
	return inserted, nil
}
