package store

import (
	"context"
	"encoding/json"
	"errors"
)

func crossSpaceDraftPathLinks(ctx context.Context, access recordAccess, anchor crossSpaceLinkRecord, kind ProjectWorkItemType,
	bindings map[string]string, queriedRelation string, values map[string][]CrossSpaceFieldValue) ([]byte, error) {
	if len(values) == 0 {
		return nil, nil
	}
	witnesses := make(map[string][]CrossSpaceFieldValue)
	for _, field := range kind.CrossSpaceFields {
		inputs := values[field.ID]
		relationID := bindings[field.ID]
		if len(inputs) == 0 || relationID == "" || relationID == queriedRelation || !field.Applies("create", anchor.flowKey) {
			continue
		}
		relation, err := loadCrossSpaceRelation(ctx, access.tx, access.actor.TenantID, relationID, false)
		if err != nil {
			if isCrossSpaceDraftPathDenial(err) {
				continue
			}
			return nil, err
		}
		ownerEndpoint, peerEndpoint, ownerMax, peerMax, outbound := relation.Source, relation.Target, relation.SourceMax, relation.TargetMax, true
		if anchor.matches(relation.Target) {
			ownerEndpoint, peerEndpoint, ownerMax, peerMax, outbound = relation.Target, relation.Source, relation.TargetMax, relation.SourceMax, false
		}
		if relation.State != crossSpaceRelationActive || !anchor.matches(ownerEndpoint) || (ownerMax != nil && len(inputs) > *ownerMax) {
			continue
		}
		for _, input := range inputs {
			err := checkCrossSpaceDraftPathWitness(ctx, access, anchor, peerEndpoint, relationID, peerMax, outbound, input)
			if isCrossSpaceDraftPathDenial(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			witnesses[relationID] = append(witnesses[relationID], input)
		}
	}
	return json.Marshal(witnesses)
}

func isCrossSpaceDraftPathDenial(err error) bool {
	var domain *Error
	return errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404)
}

func checkCrossSpaceDraftPathWitness(ctx context.Context, access recordAccess, anchor crossSpaceLinkRecord, peerEndpoint CrossSpaceRelationEndpoint,
	relationID string, peerMax *int, outbound bool, input CrossSpaceFieldValue) error {
	actor, tx := access.actor, access.tx
	revision, editor, err := authorizeRecordForm(ctx, tx, actor, input.ProjectID, true)
	if err != nil {
		return err
	}
	if !editor || revision == 0 {
		return crossSpaceLinkUnavailable()
	}
	peer, err := readCrossSpaceLinkAnchor(ctx, tx, actor, input.ProjectID, input.RecordID)
	if err != nil {
		return err
	}
	if peer.typeDisabled || !peer.matches(peerEndpoint) {
		return crossSpaceLinkUnavailable()
	}
	peerAccess, err := loadRecordAccess(ctx, tx, actor, input.ProjectID)
	if err != nil {
		return err
	}
	policy, err := peerAccess.loadRecordActionAccess(ctx, peer.ID)
	if err != nil {
		return err
	}
	if policy.policy.Update != nil {
		record, err := findRecord(ctx, tx, actor.TenantID, peer.ProjectID, peer.ID)
		if err != nil {
			return err
		}
		if err := policy.require(ctx, peerAccess, record, policy.policy.Update, false); err != nil {
			return err
		}
	}
	if peerMax != nil {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM cross_space_record_links
			WHERE tenant_id = $1 AND relation_id = $2 AND (
				($5::boolean AND (target_project_id, target_record_id) = ($3, $4)) OR
				(NOT $5::boolean AND (source_project_id, source_record_id) = ($3, $4)))`,
			actor.TenantID, relationID, peer.ProjectID, peer.ID, outbound).Scan(&count); err != nil {
			return err
		}
		if count >= *peerMax {
			return crossSpaceLinkUnavailable()
		}
	}
	return requireCrossSpaceCandidateScopes(ctx, tx, actor.TenantID, relationID, anchor, peer, true)
}

type crossSpacePathCheck struct {
	relationID     string
	source, target crossSpaceLinkRecord
}
