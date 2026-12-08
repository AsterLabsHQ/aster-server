package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/workitemkit"
)

// WorkItemCommandEngine exposes the remaining Phase-2 record commands (node
// submission flow, single/notification node intent, node assignees, workflow
// migration, and node-intent withdrawal/claim authority) to the workitem domain
// until Phase 2 migrates them out of internal/store.
func WorkItemCommandEngine(repo *Store) workitemkit.RecordCommandEngine {
	return workitemkit.RecordCommandEngine{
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
	out := workitemkit.Record{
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
	out.SetInactiveRoleIDs(record.inactiveRoleIDs)
	out.SetRecoveredRevision(record.recoveredRevision)
	return out
}

func storeRecordFromWorkItem(record workitemkit.Record) Record {
	return Record{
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
		Schedule:                (*Schedule)(record.Schedule),
		ArchivedAt:              record.ArchivedAt,
		WorkflowID:              record.WorkflowID,
		RoleAssignments:         record.RoleAssignments,
		FlowTransitions:         record.FlowTransitions,
		RoleDefinitions:         record.RoleDefinitions,
		HasNodeFlow:             record.HasNodeFlow,
		HasNewWorkflowVersion:   record.HasNewWorkflowVersion,
		TaskTemplateApplication: (*CreatedTaskTemplateApplication)(record.TaskTemplateApplication),
		inactiveRoleIDs:         record.InactiveRoleIDs(),
		recoveredRevision:       record.RecoveredRevision(),
	}
}

func workItemCreateInputFrom(input CreateRecordInput) workitemkit.CreateWorkItemInput {
	return workitemkit.CreateWorkItemInput{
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
		Schedule:                                (*workitemkit.Schedule)(input.Schedule),
		WorkflowID:                              input.WorkflowID,
		RoleAssignments:                         input.RoleAssignments,
		RoleAppearanceOverrides:                 input.RoleAppearanceOverrides,
		TaskTemplate:                            input.TaskTemplate,
		InitialLinks:                            input.InitialLinks,
		CrossSpaceFieldValues:                   input.CrossSpaceFieldValues,
		CrossSpaceRelatedView:                   input.CrossSpaceRelatedView,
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
