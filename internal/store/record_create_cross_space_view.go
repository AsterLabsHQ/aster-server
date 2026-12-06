package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/crossspacekit"
)

type CreateRecordCrossSpaceRelatedView = crossspacekit.CreateRecordCrossSpaceRelatedView

type resolvedCrossSpaceViewAttachment struct {
	link             CreateCrossSpaceRecordLinkInput
	viewID           string
	relationRevision int64
	filter           *CrossSpaceRelatedViewFilter
	workflowIDs      []string
}

func resolveCrossSpaceViewAttachment(ctx context.Context, access recordAccess, configRevision int64, typeID string,
	input CreateRecordCrossSpaceRelatedView) (*resolvedCrossSpaceViewAttachment, error) {
	tx, actor := access.tx, access.actor
	if _, _, err := authorizeRecordForm(ctx, tx, actor, input.AnchorProjectID, true); err != nil {
		return nil, maskCrossSpaceLinkMissing(err)
	}
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, input.AnchorProjectID, input.AnchorRecordID)
	if err != nil {
		return nil, maskCrossSpaceLinkMissing(err)
	}
	anchor.access.writing = true
	view, err := resolveCrossSpaceRelatedView(ctx, anchor, input.ViewID, input.SourceID)
	if err != nil {
		return nil, err
	}
	if err := view.checkGuard(anchor, input.CrossSpaceRelatedViewGuard); err != nil {
		return nil, err
	}
	if anchor.typeDisabled {
		return nil, crossSpaceLinkUnavailable()
	}
	if _, err := writableCrossSpaceLinkRecord(ctx, tx, actor, anchor.ProjectID, anchor.ID, false); err != nil {
		return nil, maskCrossSpaceLinkMissing(err)
	}
	peer := view.peer
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM active_projects WHERE tenant_id = $1 AND id = $2`,
		actor.TenantID, access.projectID).Scan(&spaceID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, crossSpaceLinkUnavailable()
		}
		return nil, err
	}
	if spaceID != peer.SpaceID || access.projectID != peer.ProjectID || typeID != peer.TypeID {
		return nil, crossSpaceLinkUnavailable()
	}
	return &resolvedCrossSpaceViewAttachment{
		link:             CreateCrossSpaceRecordLinkInput{RelationID: view.relation.ID, TargetProjectID: anchor.ProjectID, TargetRecordID: anchor.ID},
		viewID:           input.ViewID,
		relationRevision: input.ExpectedRelationRevision,
		filter:           view.source.CrossSpaceFilter,
		workflowIDs:      peer.WorkflowIDs,
	}, nil
}

type CrossSpaceRelatedViewCreateOption = crossspacekit.CrossSpaceRelatedViewCreateOption
type CrossSpaceRelatedViewCreateOptions = crossspacekit.CrossSpaceRelatedViewCreateOptions

func (s *Store) ListCrossSpaceRelatedViewCreateOptions(ctx context.Context, actor Principal, projectID, recordID string,
	input CrossSpaceLinkQueryInput) (CrossSpaceRelatedViewCreateOptions, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceRelatedViewCreateOptions{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.ListCrossSpaceRelatedViewCreateOptions(ctx, crossSpaceActor(actor), projectID, recordID, input)
}

func requireCrossSpaceViewCreationAccess(ctx context.Context, anchor crossSpaceLinkReadAnchor) error {
	tx, actor := anchor.access.tx, anchor.access.actor
	if _, _, err := authorizeRecordForm(ctx, tx, actor, anchor.ProjectID, true); err != nil {
		return err
	}
	access, err := loadRecordAccess(ctx, tx, actor, anchor.ProjectID)
	if err != nil {
		return err
	}
	policy, err := access.loadRecordActionAccess(ctx, anchor.ID)
	if err != nil || policy.policy.Update == nil {
		return err
	}
	record, err := findRecord(ctx, tx, actor.TenantID, anchor.ProjectID, anchor.ID)
	if err != nil {
		return err
	}
	return policy.require(ctx, access, record, policy.policy.Update, false)
}
