package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/workitemkit"
)

// WorkItemCommandEngine exposes the transaction-bound definition-driven record
// pipeline to the workitem domain command surface. Every hook keeps the
// established lock order and idempotency replay of the record pipeline and
// writes workitem-owned tables only through the injected domain writers.
func WorkItemCommandEngine(repo *Store) workitemkit.RecordCommandEngine {
	return workitemkit.RecordCommandEngine{
		CreateWorkItem: func(ctx context.Context, actor workitemkit.Actor, projectID string, input workitemkit.CreateWorkItemInput, key string) (workitemkit.Record, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return workitemkit.Record{}, err
			}
			record, err := repo.createRecordCommand(ctx, principal, projectID, createRecordInputFromWorkItem(input), key, true)
			if err != nil {
				return workitemkit.Record{}, err
			}
			return workItemRecordFrom(record), nil
		},
		UpdateWorkItem: func(ctx context.Context, actor workitemkit.Actor, projectID, recordID string, input workitemkit.UpdateWorkItemInput) (workitemkit.Record, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return workitemkit.Record{}, err
			}
			record, err := repo.updateWorkItemCommand(ctx, principal, projectID, recordID, updateWorkItemInputFromWorkItem(input))
			if err != nil {
				return workitemkit.Record{}, err
			}
			return workItemRecordFrom(record), nil
		},
		SetRecordArchived: func(ctx context.Context, actor workitemkit.Actor, projectID, recordID string, revision WorkItemRevision, archived bool) (workitemkit.Record, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return workitemkit.Record{}, err
			}
			record, err := repo.setRecordArchivedCommand(ctx, principal, projectID, recordID, revision, archived)
			if err != nil {
				return workitemkit.Record{}, err
			}
			return workItemRecordFrom(record), nil
		},
		DeleteRecord: func(ctx context.Context, actor workitemkit.Actor, projectID, recordID string, revision WorkItemRevision) error {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return err
			}
			return repo.deleteRecordCommand(ctx, principal, projectID, recordID, revision)
		},
		RecordRecycleBin: func(ctx context.Context, actor workitemkit.Actor, projectID string, input RecordPageQuery) (workitemkit.RecordRecycleBinPage, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return workitemkit.RecordRecycleBinPage{}, err
			}
			page, err := repo.recordRecycleBinQuery(ctx, principal, projectID, input)
			if err != nil {
				return workitemkit.RecordRecycleBinPage{}, err
			}
			result := workitemkit.RecordRecycleBinPage{Items: make([]workitemkit.RecordRecycleBinEntry, len(page.Items)), NextCursor: page.NextCursor}
			for i, entry := range page.Items {
				result.Items[i] = workItemRecycleBinEntryFrom(entry)
			}
			return result, nil
		},
		RestoreRecordFromRecycleBin: func(ctx context.Context, actor workitemkit.Actor, projectID, recordID string, revision WorkItemRevision) (workitemkit.RecordRecycleBinEntry, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return workitemkit.RecordRecycleBinEntry{}, err
			}
			entry, err := repo.restoreRecordFromRecycleBinCommand(ctx, principal, projectID, recordID, revision)
			if err != nil {
				return workitemkit.RecordRecycleBinEntry{}, err
			}
			return workItemRecycleBinEntryFrom(entry), nil
		},
		PreviewRecordBatchUpdate: func(ctx context.Context, actor workitemkit.Actor, projectID string, input workitemkit.RecordBatchUpdateInput) (RecordBatchUpdatePreview, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return RecordBatchUpdatePreview{}, err
			}
			return repo.previewRecordBatchUpdateCommand(ctx, principal, projectID, recordBatchUpdateInputFromWorkItem(input))
		},
		ApplyRecordBatchUpdate: func(ctx context.Context, actor workitemkit.Actor, projectID string, input workitemkit.RecordBatchUpdateInput) (WorkItemBatchResult, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return WorkItemBatchResult{}, err
			}
			return repo.applyRecordBatchUpdateCommand(ctx, principal, projectID, recordBatchUpdateInputFromWorkItem(input))
		},
		PreviewRecordBatchTransition: func(ctx context.Context, actor workitemkit.Actor, projectID string, input RecordBatchTransitionInput) (RecordBatchUpdatePreview, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return RecordBatchUpdatePreview{}, err
			}
			return repo.previewRecordBatchTransitionCommand(ctx, principal, projectID, input)
		},
		ApplyRecordBatchTransition: func(ctx context.Context, actor workitemkit.Actor, projectID string, input RecordBatchTransitionInput) (WorkItemBatchResult, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return WorkItemBatchResult{}, err
			}
			return repo.applyRecordBatchTransitionCommand(ctx, principal, projectID, input)
		},
		PreviewRecordBatchLifecycle: func(ctx context.Context, actor workitemkit.Actor, projectID string, input RecordBatchLifecycleInput) (RecordBatchLifecyclePreview, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return RecordBatchLifecyclePreview{}, err
			}
			return repo.previewRecordBatchLifecycleCommand(ctx, principal, projectID, input)
		},
		ApplyRecordBatchLifecycle: func(ctx context.Context, actor workitemkit.Actor, projectID string, input RecordBatchLifecycleInput) (RecordBatchLifecycleResult, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return RecordBatchLifecycleResult{}, err
			}
			return repo.applyRecordBatchLifecycleCommand(ctx, principal, projectID, input)
		},
		PreviewRecordNodeIntentBatch: func(ctx context.Context, actor workitemkit.Actor, projectID string, input RecordBatchNodeActionInput) (RecordBatchUpdatePreview, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return RecordBatchUpdatePreview{}, err
			}
			return repo.previewRecordNodeIntentBatchCommand(ctx, principal, projectID, input)
		},
		EnqueueRecordNodeIntentBatch: func(ctx context.Context, actor workitemkit.Actor, projectID string, input RecordBatchNodeActionInput) (RecordNodeIntentReceipt, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return RecordNodeIntentReceipt{}, err
			}
			return repo.enqueueRecordNodeIntentBatchCommand(ctx, principal, projectID, input)
		},
		RecordNodeSubmissionFlow: func(ctx context.Context, actor workitemkit.Actor, projectID, recordID string) (RecordNodeFlow, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return RecordNodeFlow{}, err
			}
			return repo.recordNodeSubmissionFlowQuery(ctx, principal, projectID, recordID)
		},
		EnqueueRecordNodeIntent: func(ctx context.Context, actor workitemkit.Actor, projectID, recordID, nodeID, key string, input RecordNodeActionInput) (RecordNodeIntentReceipt, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return RecordNodeIntentReceipt{}, err
			}
			return repo.enqueueRecordNodeIntentCommand(ctx, principal, projectID, recordID, nodeID, key, input)
		},
		EnqueueRecordNodeNotificationIntent: func(ctx context.Context, actor workitemkit.Actor, projectID, recordID, nodeID, key, token string, input RecordNodeActionInput) (RecordNodeIntentReceipt, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return RecordNodeIntentReceipt{}, err
			}
			return repo.enqueueRecordNodeNotificationIntentCommand(ctx, principal, projectID, recordID, nodeID, key, token, input)
		},
		SetRecordNodeAssignees: func(ctx context.Context, actor workitemkit.Actor, projectID, recordID, nodeID string, input SetRecordNodeAssigneesInput) (RecordNodeFlow, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return RecordNodeFlow{}, err
			}
			return repo.setRecordNodeAssigneesCommand(ctx, principal, projectID, recordID, nodeID, input)
		},
		PreviewRecordWorkflowMigration: func(ctx context.Context, actor workitemkit.Actor, projectID string, input RecordWorkflowMigrationInput) (RecordWorkflowMigrationPreview, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return RecordWorkflowMigrationPreview{}, err
			}
			return repo.previewRecordWorkflowMigrationCommand(ctx, principal, projectID, input)
		},
		ApplyRecordWorkflowMigration: func(ctx context.Context, actor workitemkit.Actor, projectID string, input RecordWorkflowMigrationInput, previewHash string) (workitemkit.RecordWorkflowMigrationResult, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return workitemkit.RecordWorkflowMigrationResult{}, err
			}
			result, err := repo.applyRecordWorkflowMigrationCommand(ctx, principal, projectID, input, previewHash)
			if err != nil {
				return workitemkit.RecordWorkflowMigrationResult{}, err
			}
			items := make([]workitemkit.Record, len(result.Items))
			for i, record := range result.Items {
				items[i] = workItemRecordFrom(record)
			}
			if result.Items == nil {
				items = nil
			}
			return workitemkit.RecordWorkflowMigrationResult{Items: items, Outcomes: result.Outcomes}, nil
		},
		AuthorizeNodeIntentWithdrawal: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string) error {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return err
			}
			return authorizeNodeIntentWithdrawal(ctx, tx, principal, projectID)
		},
		ClaimNodeIntentAuthority: repo.claimNodeIntentAuthority,
	}
}

func workItemRecordFrom(record Record) workitemkit.Record {
	return workitemkit.Record{
		ID:                      record.ID,
		Parent:                  record.Parent,
		ChildCount:              record.ChildCount,
		DisplayCode:             record.DisplayCode,
		TypeID:                  record.TypeID,
		BusinessLineID:          record.BusinessLineID,
		Title:                   record.Title,
		Status:                  record.Status,
		Values:                  record.Values,
		WorkItemRevision:        record.WorkItemRevision,
		Revision:                record.Revision,
		OwnerID:                 record.OwnerID,
		AssigneeIDs:             record.AssigneeIDs,
		PredecessorIDs:          record.PredecessorIDs,
		Workflow:                record.Workflow,
		Schedule:                (*workitemkit.Schedule)(record.Schedule),
		ArchivedAt:              record.ArchivedAt,
		WorkflowID:              record.WorkflowID,
		RoleAssignments:         record.RoleAssignments,
		FlowTransitions:         record.FlowTransitions,
		RoleDefinitions:         record.RoleDefinitions,
		HasNodeFlow:             record.HasNodeFlow,
		HasNewWorkflowVersion:   record.HasNewWorkflowVersion,
		TaskTemplateApplication: (*workitemkit.CreatedTaskTemplateApplication)(record.TaskTemplateApplication),
	}
}

func workItemRecycleBinEntryFrom(entry RecordRecycleBinEntry) workitemkit.RecordRecycleBinEntry {
	return workitemkit.RecordRecycleBinEntry{
		ID:                entry.ID,
		TypeID:            entry.TypeID,
		Title:             entry.Title,
		DisplayCode:       entry.DisplayCode,
		Revision:          entry.Revision,
		DeletedAt:         entry.DeletedAt,
		DeletedByMemberID: entry.DeletedByMemberID,
		ArchivedAt:        entry.ArchivedAt,
	}
}

func createRecordInputFromWorkItem(input workitemkit.CreateWorkItemInput) CreateRecordInput {
	return CreateRecordInput{
		ExpectedConfigRevision:                  input.ExpectedConfigRevision,
		ExpectedWorkflowID:                      input.ExpectedWorkflowID,
		ExpectedRoleDefaultsRevision:            input.ExpectedRoleDefaultsRevision,
		ExpectedCrossSpaceFieldBindingsRevision: input.ExpectedCrossSpaceFieldBindingsRevision,
		ExpectedBusinessLineDirectoryRevision:   input.ExpectedBusinessLineDirectoryRevision,
		TypeID:                                  input.TypeID,
		BusinessLineID:                          input.BusinessLineID,
		SkipBusinessLineDefault:                 input.SkipBusinessLineDefault,
		Title:                                   input.Title,
		Values:                                  input.Values,
		OwnerID:                                 input.OwnerID,
		OwnerNodeID:                             input.OwnerNodeID,
		AssigneeIDs:                             input.AssigneeIDs,
		Schedule:                                (*Schedule)(input.Schedule),
		WorkflowID:                              input.WorkflowID,
		RoleAssignments:                         input.RoleAssignments,
		RoleAppearanceOverrides:                 input.RoleAppearanceOverrides,
		TaskTemplate:                            input.TaskTemplate,
		InitialLinks:                            input.InitialLinks,
		CrossSpaceFieldValues:                   input.CrossSpaceFieldValues,
		CrossSpaceRelatedView:                   input.CrossSpaceRelatedView,
	}
}

func updateWorkItemInputFromWorkItem(input workitemkit.UpdateWorkItemInput) UpdateWorkItemInput {
	return UpdateWorkItemInput{
		UpdateRecordInput: UpdateRecordInput{
			ExpectedConfigRevision:  input.ExpectedConfigRevision,
			Title:                   input.Title,
			BusinessLineID:          input.BusinessLineID,
			Values:                  input.Values,
			Status:                  input.Status,
			AssigneeIDs:             input.AssigneeIDs,
			Schedule:                (*Schedule)(input.Schedule),
			RoleAssignments:         input.RoleAssignments,
			RoleAppearanceOverrides: input.RoleAppearanceOverrides,
			TransitionValues:        input.TransitionValues,
		},
		Revision: input.Revision,
	}
}

func recordBatchUpdateInputFromWorkItem(input workitemkit.RecordBatchUpdateInput) RecordBatchUpdateInput {
	return RecordBatchUpdateInput{
		ExpectedConfigRevision: input.ExpectedConfigRevision,
		Items:                  input.Items,
		Values:                 input.Values,
		AssigneeIDs:            input.AssigneeIDs,
		Schedule:               (*Schedule)(input.Schedule),
		PreviewHash:            input.PreviewHash,
		IdempotencyKey:         input.IdempotencyKey,
	}
}
