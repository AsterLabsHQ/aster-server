package store

import "context"

type adjustableCrossSpacePeer struct {
	access         recordAccess
	configRevision int64
}

func listBoundedCrossSpaceViewCandidates(ctx context.Context, anchor crossSpaceLinkReadAnchor, view crossSpaceResolvedRelatedView,
	input CrossSpaceCandidateQueryInput, position crossSpaceLinkPosition, limit int, scope string,
	saved relatedViewCandidateFilter) (CrossSpaceCandidatePage, error) {
	tx, actor := anchor.access.tx, anchor.access.actor
	sourceFilter := view.source.CrossSpaceFilter
	scanLimit := max(limit, relatedViewAdjustableScanLimit)
	if input.Adjustable {
		// Target visibility, scope, paths and existing edges stay in the raw
		// query. Source predicates can be satisfied by a proposed field patch.
		sourceFilter = nil
		scanLimit = relatedViewAdjustableScanLimit
	}
	window, err := crossSpaceCandidateItems(ctx, tx, actor, anchor.crossSpaceLinkRecord, view.selection.relationID, view.peer,
		input.Search, position, scanLimit, scope, true, view.selection.direction, sourceFilter)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	planned := make([]relatedViewProspectiveCandidate, 0, len(window.Items))
	rawPositions := make([]int, 0, len(window.Items))
	projects := make(map[string]adjustableCrossSpacePeer)
	for index, candidate := range window.Items {
		item := relatedViewProspectiveCandidate{target: RelatedViewAttachTarget{ProjectID: candidate.ProjectID, RecordID: candidate.ID}}
		if input.Adjustable {
			peer, err := crossSpaceAdjustablePeer(ctx, anchor.access, candidate.ProjectID, projects)
			if err != nil {
				return CrossSpaceCandidatePage{}, err
			}
			include, patch, err := crossSpaceViewAdjustableCandidate(ctx, anchor, view, peer, candidate.ID)
			if err != nil && !skipRelatedViewAdjustmentCandidate(err) {
				return CrossSpaceCandidatePage{}, err
			}
			if err != nil || !include {
				continue
			}
			item.patch = patch
		}
		planned = append(planned, item)
		rawPositions = append(rawPositions, index)
		if !saved.active() && len(planned) == limit {
			break
		}
	}
	var matched map[RelatedViewAttachTarget]bool
	if saved.active() && len(planned) != 0 {
		matched, err = saved.match(ctx, planned)
		if err != nil {
			return CrossSpaceCandidatePage{}, err
		}
	}
	result := CrossSpaceCandidatePage{Items: make([]CrossSpaceRecordEndpoint, 0, min(limit, len(planned))), NextCursor: window.NextCursor}
	for i, item := range planned {
		if saved.active() && !matched[item.target] {
			continue
		}
		index := rawPositions[i]
		candidate := window.Items[index]
		candidate.RequiresAdjustment = len(item.patch) != 0
		result.Items = append(result.Items, candidate)
		if len(result.Items) == limit {
			if index+1 < len(window.Items) || window.NextCursor != "" {
				result.NextCursor = encodeCrossSpaceCursor(scope, candidate.ProjectID, candidate.ID)
			}
			break
		}
	}
	return result, nil
}

func crossSpaceAdjustablePeer(ctx context.Context, anchor recordAccess, projectID string,
	projects map[string]adjustableCrossSpacePeer) (adjustableCrossSpacePeer, error) {
	if peer, ok := projects[projectID]; ok {
		return peer, nil
	}
	revision, _, err := authorizeRecordForm(ctx, anchor.tx, anchor.actor, projectID, true)
	if err != nil {
		return adjustableCrossSpacePeer{}, err
	}
	access, err := loadRecordAccess(ctx, anchor.tx, anchor.actor, projectID)
	if err != nil {
		return adjustableCrossSpacePeer{}, err
	}
	peer := adjustableCrossSpacePeer{access: access, configRevision: revision}
	projects[projectID] = peer
	return peer, nil
}

func crossSpaceViewAdjustableCandidate(ctx context.Context, anchor crossSpaceLinkReadAnchor, view crossSpaceResolvedRelatedView,
	peer adjustableCrossSpacePeer, recordID string) (include bool, patch []byte, err error) {
	filter := view.source.CrossSpaceFilter
	matches, err := crossSpaceRelatedViewFilterMatches(ctx, peer.access, filter, recordID)
	if err != nil || matches {
		return matches, nil, err
	}
	item, err := planRelatedViewFieldAdjustments(ctx, peer.access, peer.configRevision, recordID, nil, filter, true)
	if err != nil {
		return false, nil, err
	}
	matches, err = relatedViewProspectiveFilterMatches(ctx, peer.access, item, nil, filter)
	if err != nil || !matches {
		return false, nil, err
	}
	patch, err = relatedViewAdjustmentPatch(item)
	if err != nil {
		return false, nil, err
	}
	tx, tenantID := peer.access.tx, peer.access.actor.TenantID
	counterpart, err := loadCrossSpaceLinkRecord(ctx, tx, tenantID, item.ProjectID, recordID)
	if err != nil {
		return false, nil, err
	}
	path, err := crossSpaceViewAttachTargetPath(anchor.crossSpaceLinkRecord, counterpart, view.relation)
	if err != nil {
		return false, nil, err
	}
	// The raw query already checked shared-path mediators in other spaces, so
	// updating peer attributes only affects the two endpoint binding policies.
	allowed, err := crossSpaceCandidateScopesMatch(ctx, tx, tenantID, path.relationID, path.source, path.target, false, item.ProjectID, patch)
	return allowed, patch, err
}
