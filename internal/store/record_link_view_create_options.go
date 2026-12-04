package store

import (
	"context"
	"database/sql"
	"slices"

	"ones.local/backend/internal/authzsql"
)

type RecordLinkViewCreateOptions struct {
	TypeID                 string                  `json:"typeId"`
	Workflows              []RecordFormWorkflow    `json:"workflows"`
	DefaultWorkflowID      string                  `json:"defaultWorkflowId,omitempty"`
	ExpectedConfigRevision int64                   `json:"expectedConfigRevision"`
	InitialLink            CreateRecordInitialLink `json:"initialLink"`
}

func (s *Store) LocalRelatedViewCreateOptions(ctx context.Context, actor Principal, projectID, recordID, viewID, sourceID string) (RecordLinkViewCreateOptions, error) {
	if !ValidWorkItemID(recordID) || viewID == "" || !validRelatedViewSource(viewID, sourceID) {
		return RecordLinkViewCreateOptions{}, invalid("invalid_record_link_view", "请选择有效的工作项和关联视图来源")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordLinkViewCreateOptions{}, err
	}
	defer tx.Rollback()
	revision, editable, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
	if err != nil {
		return RecordLinkViewCreateOptions{}, err
	}
	if actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsRead, false); err != nil {
			return RecordLinkViewCreateOptions{}, err
		}
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordLinkViewCreateOptions{}, err
	}
	if err := access.checkRecordVisibility(ctx, recordID, authzsql.Active); err != nil {
		return RecordLinkViewCreateOptions{}, err
	}
	view, err := resolveRecordLinkView(ctx, access, recordID, revision, viewID, sourceID)
	if err != nil {
		return RecordLinkViewCreateOptions{}, err
	}
	if _, _, err := access.loadCreatableRecordType(ctx, view.counterpartTypeID, false); err != nil {
		return RecordLinkViewCreateOptions{}, err
	}
	form, err := projectRecordForm(ctx, access, Record{TypeID: view.counterpartTypeID}, revision, true, editable)
	if err != nil {
		return RecordLinkViewCreateOptions{}, err
	}
	direction := "forward"
	if view.source.Direction == recordLinkOutbound {
		direction = "reverse"
	}
	options := RecordLinkViewCreateOptions{
		TypeID: form.TypeID, Workflows: make([]RecordFormWorkflow, 0, len(form.Workflows)),
		ExpectedConfigRevision: revision,
		InitialLink: CreateRecordInitialLink{RelationID: view.source.RelationID, Direction: direction, RecordID: recordID,
			ViewID: viewID, SourceID: sourceID, ExpectedFormID: view.formID, ExpectedAnchorRevision: view.anchorRevision},
	}
	allowed := view.source.WorkflowIDs
	for _, workflow := range form.Workflows {
		if len(allowed) > 0 && !slices.Contains(allowed, workflow.ID) {
			continue
		}
		options.Workflows = append(options.Workflows, workflow)
		if workflow.ID == form.DefaultWorkflowID {
			options.DefaultWorkflowID = workflow.ID
		}
	}
	return options, tx.Commit()
}
