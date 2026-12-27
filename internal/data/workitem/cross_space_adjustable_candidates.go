package workitem

import (
	"context"
	"errors"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
)

type adjustableCrossSpacePeer struct {
	access         recordAccess
	configRevision int64
}

func (s *Service) filterBoundedCrossSpaceViewCandidates(ctx context.Context, anchor crossSpaceLinkReadAnchor, view crossSpaceResolvedRelatedView,
	input crossspacemodel.CrossSpaceCandidateQueryInput, window crossspacemodel.CrossSpaceCandidatePage, limit int, scope string,
	saved relatedViewCandidateFilter, scopes crossspacetx.CandidateScopeEvaluator) (crossspacemodel.CrossSpaceCandidatePage, error) {
	planned := make([]relatedViewProspectiveCandidate, 0, len(window.Items))
	rawPositions := make([]int, 0, len(window.Items))
	projects := make(map[string]adjustableCrossSpacePeer)
	for index, candidate := range window.Items {
		item := relatedViewProspectiveCandidate{target: workitembiz.RelatedViewAttachTarget{ProjectID: candidate.ProjectID, RecordID: candidate.ID}}
		if input.Adjustable {
			peer, err := crossSpaceAdjustablePeer(ctx, anchor.access, candidate.ProjectID, projects)
			if err != nil {
				return crossspacemodel.CrossSpaceCandidatePage{}, err
			}
			include, patch, err := s.crossSpaceViewAdjustableCandidate(ctx, anchor, view, peer, candidate.ID, scopes)
			if err != nil && !skipRelatedViewAdjustmentCandidate(err) {
				return crossspacemodel.CrossSpaceCandidatePage{}, err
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
	var matched map[workitembiz.RelatedViewAttachTarget]bool
	var err error
	if saved.active() && len(planned) != 0 {
		matched, err = saved.match(ctx, planned)
		if err != nil {
			return crossspacemodel.CrossSpaceCandidatePage{}, err
		}
	}
	result := crossspacemodel.CrossSpaceCandidatePage{Items: make([]crossspacemodel.CrossSpaceRecordEndpoint, 0, min(limit, len(planned))), NextCursor: window.NextCursor}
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
				result.NextCursor = crossspacemodel.EncodeCursor(scope, candidate.ProjectID, candidate.ID)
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

func (s *Service) crossSpaceViewAdjustableCandidate(ctx context.Context, anchor crossSpaceLinkReadAnchor, view crossSpaceResolvedRelatedView,
	peer adjustableCrossSpacePeer, recordID string, scopes crossspacetx.CandidateScopeEvaluator) (include bool, patch []byte, err error) {
	filter := view.source.CrossSpaceFilter
	matches, err := crossSpaceRelatedViewFilterMatches(ctx, peer.access, filter, recordID)
	if err != nil || matches {
		return matches, nil, err
	}
	item, err := s.planRelatedViewFieldAdjustments(ctx, peer.access, peer.configRevision, recordID, nil, filter, true)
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
	tx, tenantID := peer.access.tx, peer.access.actor.TenantID()
	counterpart, err := loadCrossSpaceLinkRecord(ctx, tx, tenantID, item.ProjectID, recordID, false)
	if err != nil {
		return false, nil, err
	}
	source, target, err := crossSpaceViewAttachEndpoints(anchor.crossSpaceLinkRecord, counterpart, view.relation)
	if err != nil {
		return false, nil, err
	}
	if scopes == nil {
		return false, nil, errors.New("cross-space candidate scope evaluator not configured")
	}
	// The candidate query already checked shared-path witnesses. Recheck the
	// endpoint binding policies against the prospective work-item values.
	allowed, err := scopes(ctx, tx, tenantID, view.relation.ID, crossSpaceLinkRecordValue(source), crossSpaceLinkRecordValue(target), false, item.ProjectID, patch)
	return allowed, patch, err
}

func crossSpaceViewAttachEndpoints(anchor, counterpart crossSpaceLinkRecord, relation crossspacemodel.CrossSpaceRelation) (crossSpaceLinkRecord, crossSpaceLinkRecord, error) {
	if relation.State == crossspacemodel.RelationActive && !anchor.typeDisabled && !counterpart.typeDisabled {
		switch {
		case anchor.matches(relation.Source) && counterpart.matches(relation.Target):
			return anchor, counterpart, nil
		case anchor.matches(relation.Target) && counterpart.matches(relation.Source):
			return counterpart, anchor, nil
		}
	}
	return crossSpaceLinkRecord{}, crossSpaceLinkRecord{}, crossSpaceLinkUnavailable()
}
