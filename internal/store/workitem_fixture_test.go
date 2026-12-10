package store_test

import (
	"context"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func workItemServiceForTest(repo *store.Store) *workitemfixture.Service {
	return store.WorkItemServiceForTest(repo)
}

func workItemActorForTest(principal store.Principal) workitemfixture.Actor {
	return store.WorkItemActorForTest(principal)
}

func fromWorkItemRecord(in workitemfixture.Record) store.Record {
	var schedule *store.Schedule
	if in.Schedule != nil {
		copied := store.Schedule{
			StartDate:       in.Schedule.StartDate,
			DueDate:         in.Schedule.DueDate,
			EstimateMinutes: in.Schedule.EstimateMinutes,
		}
		schedule = &copied
	}
	var taskTemplateApp *store.CreatedTaskTemplateApplication
	if in.TaskTemplateApplication != nil {
		copied := store.CreatedTaskTemplateApplication{
			TemplateID: in.TaskTemplateApplication.TemplateID,
			TaskIDs:    in.TaskTemplateApplication.TaskIDs,
		}
		taskTemplateApp = &copied
	}
	return store.Record{
		ID:                      in.ID,
		Parent:                  in.Parent,
		ChildCount:              in.ChildCount,
		DisplayCode:             in.DisplayCode,
		TypeID:                  in.TypeID,
		BusinessLineID:          in.BusinessLineID,
		Title:                   in.Title,
		Status:                  in.Status,
		Values:                  in.Values,
		WorkItemRevision:        store.WorkItemRevision(in.WorkItemRevision),
		Revision:                in.Revision,
		OwnerID:                 in.OwnerID,
		AssigneeIDs:             in.AssigneeIDs,
		PredecessorIDs:          in.PredecessorIDs,
		Workflow:                in.Workflow,
		Schedule:                schedule,
		ArchivedAt:              in.ArchivedAt,
		WorkflowID:              in.WorkflowID,
		RoleAssignments:         in.RoleAssignments,
		FlowTransitions:         in.FlowTransitions,
		RoleDefinitions:         in.RoleDefinitions,
		HasNodeFlow:             in.HasNodeFlow,
		HasNewWorkflowVersion:   in.HasNewWorkflowVersion,
		TaskTemplateApplication: taskTemplateApp,
	}
}

func fromWorkItemRecords(in []workitemfixture.Record) []store.Record {
	if in == nil {
		return nil
	}
	out := make([]store.Record, len(in))
	for i := range in {
		out[i] = fromWorkItemRecord(in[i])
	}
	return out
}

func readWorkItemRecord(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID string) (store.Record, error) {
	record, err := workItemServiceForTest(repo).Record(ctx, workItemActorForTest(actor), projectID, recordID)
	if err != nil {
		return store.Record{}, workItemQueryTestError(err)
	}
	return fromWorkItemRecord(record), nil
}

func readWorkItemWorkspace(repo *store.Store, ctx context.Context, actor store.Principal, projectID string) (store.Workspace, error) {
	ws, err := workItemServiceForTest(repo).Workspace(ctx, workItemActorForTest(actor), projectID)
	if err != nil {
		return store.Workspace{}, workItemQueryTestError(err)
	}
	return store.Workspace{
		Project:        ws.Project,
		Role:           ws.Role,
		ConfigRevision: ws.ConfigRevision,
		Types:          ws.Types,
		Modules:        ws.Modules,
		Relations:      ws.Relations,
		Records:        fromWorkItemRecords(ws.Records),
		Members:        ws.Members,
		Links:          ws.Links,
		Definition:     ws.Definition,
	}, nil
}

func readWorkItemMyWork(repo *store.Store, ctx context.Context, actor store.Principal, query store.MyWorkQuery) (store.MyWorkPage, error) {
	page, err := workItemServiceForTest(repo).MyWork(ctx, workItemActorForTest(actor), query)
	if err != nil {
		return store.MyWorkPage{}, workItemQueryTestError(err)
	}
	items := make([]store.MyWorkItem, len(page.Items))
	for i, item := range page.Items {
		items[i] = store.MyWorkItem{
			Project:  item.Project,
			Record:   fromWorkItemRecord(item.Record),
			TypeName: item.TypeName,
		}
	}
	return store.MyWorkPage{
		Items:      items,
		NextCursor: page.NextCursor,
	}, nil
}

func readWorkItemProjectRecordSchema(repo *store.Store, ctx context.Context, actor store.Principal, projectID string) (store.ProjectRecordSchema, error) {
	schema, err := workItemServiceForTest(repo).ProjectRecordSchema(ctx, workItemActorForTest(actor), projectID)
	if err != nil {
		return store.ProjectRecordSchema{}, workItemQueryTestError(err)
	}
	return schema, nil
}

func readWorkItemCreateRecordForm(repo *store.Store, ctx context.Context, actor store.Principal, projectID, typeID string) (store.RecordForm, error) {
	form, err := workItemServiceForTest(repo).CreateRecordForm(ctx, workItemActorForTest(actor), projectID, typeID)
	if err != nil {
		return store.RecordForm{}, workItemQueryTestError(err)
	}
	return form, nil
}

func readWorkItemRecordDetailForm(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID string) (store.RecordForm, error) {
	form, err := workItemServiceForTest(repo).RecordDetailForm(ctx, workItemActorForTest(actor), projectID, recordID)
	if err != nil {
		return store.RecordForm{}, workItemQueryTestError(err)
	}
	return form, nil
}

func readWorkItemRecordRollups(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID string) (store.RecordRollups, error) {
	rollups, err := workItemServiceForTest(repo).RecordRollups(ctx, workItemActorForTest(actor), projectID, recordID)
	if err != nil {
		return store.RecordRollups{}, workItemQueryTestError(err)
	}
	return rollups, nil
}

type testArchivedRecordPage struct {
	Items      []store.Record
	NextCursor string
}

func readWorkItemArchivedRecords(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, query store.RecordPageQuery) (testArchivedRecordPage, error) {
	page, err := workItemServiceForTest(repo).ArchivedRecords(ctx, workItemActorForTest(actor), projectID, query)
	if err != nil {
		return testArchivedRecordPage{}, workItemQueryTestError(err)
	}
	return testArchivedRecordPage{
		Items:      fromWorkItemRecords(page.Items),
		NextCursor: page.NextCursor,
	}, nil
}

func readWorkItemRecordHistory(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID string, query store.RecordPageQuery) (store.RecordHistoryPage, error) {
	page, err := workItemServiceForTest(repo).RecordHistory(ctx, workItemActorForTest(actor), projectID, recordID, query)
	if err != nil {
		return store.RecordHistoryPage{}, workItemQueryTestError(err)
	}
	return page, nil
}

func toWorkItemSchedule(in *store.Schedule) *workitemfixture.Schedule {
	if in == nil {
		return nil
	}
	copied := workitemfixture.Schedule{
		StartDate:       in.StartDate,
		DueDate:         in.DueDate,
		EstimateMinutes: in.EstimateMinutes,
	}
	return &copied
}

func toWorkItemCreateInput(in store.CreateRecordInput) workitemfixture.CreateWorkItemInput {
	return workitemfixture.CreateWorkItemInput{
		ExpectedConfigRevision:                  in.ExpectedConfigRevision,
		ExpectedWorkflowID:                      in.ExpectedWorkflowID,
		ExpectedRoleDefaultsRevision:            in.ExpectedRoleDefaultsRevision,
		ExpectedCrossSpaceFieldBindingsRevision: in.ExpectedCrossSpaceFieldBindingsRevision,
		ExpectedBusinessLineDirectoryRevision:   in.ExpectedBusinessLineDirectoryRevision,
		TypeID:                                  in.TypeID,
		BusinessLineID:                          in.BusinessLineID,
		SkipBusinessLineDefault:                 in.SkipBusinessLineDefault,
		Title:                                   in.Title,
		Values:                                  in.Values,
		OwnerID:                                 in.OwnerID,
		OwnerNodeID:                             in.OwnerNodeID,
		AssigneeIDs:                             in.AssigneeIDs,
		Schedule:                                toWorkItemSchedule(in.Schedule),
		WorkflowID:                              in.WorkflowID,
		RoleAssignments:                         in.RoleAssignments,
		RoleAppearanceOverrides:                 in.RoleAppearanceOverrides,
		TaskTemplate:                            in.TaskTemplate,
		InitialLinks:                            in.InitialLinks,
		CrossSpaceFieldValues:                   in.CrossSpaceFieldValues,
		CrossSpaceRelatedView:                   in.CrossSpaceRelatedView,
	}
}

func toWorkItemUpdateInput(in store.UpdateWorkItemInput) workitemfixture.UpdateWorkItemInput {
	return workitemfixture.UpdateWorkItemInput{
		ExpectedConfigRevision:  in.ExpectedConfigRevision,
		Title:                   in.Title,
		BusinessLineID:          in.BusinessLineID,
		Values:                  in.Values,
		Status:                  in.Status,
		AssigneeIDs:             in.AssigneeIDs,
		Schedule:                toWorkItemSchedule(in.Schedule),
		RoleAssignments:         in.RoleAssignments,
		RoleAppearanceOverrides: in.RoleAppearanceOverrides,
		TransitionValues:        in.TransitionValues,
		Revision:                in.Revision,
	}
}

func toWorkItemUpdateRecordInput(in store.UpdateRecordInput) workitemfixture.UpdateRecordTxInput {
	return workitemfixture.UpdateRecordTxInput{
		ExpectedConfigRevision:  in.ExpectedConfigRevision,
		Revision:                in.Revision,
		Title:                   in.Title,
		BusinessLineID:          in.BusinessLineID,
		Values:                  in.Values,
		Status:                  in.Status,
		AssigneeIDs:             in.AssigneeIDs,
		Schedule:                toWorkItemSchedule(in.Schedule),
		RoleAssignments:         in.RoleAssignments,
		RoleAppearanceOverrides: in.RoleAppearanceOverrides,
		TransitionValues:        in.TransitionValues,
	}
}

func createRecordForTest(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input store.CreateRecordInput, key string) (store.Record, error) {
	record, err := workItemServiceForTest(repo).CreateRecord(ctx, workItemActorForTest(actor), projectID, toWorkItemCreateInput(input), key)
	if err != nil {
		return store.Record{}, workItemQueryTestError(err)
	}
	return fromWorkItemRecord(record), nil
}

func updateRecordForTest(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID string, input store.UpdateRecordInput) (store.Record, error) {
	record, err := workItemServiceForTest(repo).UpdateRecord(ctx, workItemActorForTest(actor), projectID, recordID, toWorkItemUpdateRecordInput(input))
	if err != nil {
		return store.Record{}, workItemQueryTestError(err)
	}
	return fromWorkItemRecord(record), nil
}

func createWorkItemRecord(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input store.CreateRecordInput, key string) (store.Record, error) {
	record, err := workItemServiceForTest(repo).CreateWorkItem(ctx, workItemActorForTest(actor), projectID, toWorkItemCreateInput(input), key)
	if err != nil {
		return store.Record{}, workItemQueryTestError(err)
	}
	return fromWorkItemRecord(record), nil
}

func updateWorkItemRecord(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID string, input store.UpdateWorkItemInput) (store.Record, error) {
	record, err := workItemServiceForTest(repo).UpdateWorkItem(ctx, workItemActorForTest(actor), projectID, recordID, toWorkItemUpdateInput(input))
	if err != nil {
		return store.Record{}, workItemQueryTestError(err)
	}
	return fromWorkItemRecord(record), nil
}

func setWorkItemArchived(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID string, revision store.WorkItemRevision, archived bool) (store.Record, error) {
	record, err := workItemServiceForTest(repo).SetRecordArchived(ctx, workItemActorForTest(actor), projectID, recordID, revision, archived)
	if err != nil {
		return store.Record{}, workItemQueryTestError(err)
	}
	return fromWorkItemRecord(record), nil
}

func deleteWorkItemRecord(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID string, revision store.WorkItemRevision) error {
	return workItemQueryTestError(workItemServiceForTest(repo).DeleteRecord(ctx, workItemActorForTest(actor), projectID, recordID, revision))
}

func readWorkItemRecycleBin(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input store.RecordPageQuery) (workitemfixture.RecordRecycleBinPage, error) {
	page, err := workItemServiceForTest(repo).RecordRecycleBin(ctx, workItemActorForTest(actor), projectID, input)
	if err != nil {
		return workitemfixture.RecordRecycleBinPage{}, workItemQueryTestError(err)
	}
	return page, nil
}

func restoreWorkItemFromRecycleBin(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID string, revision store.WorkItemRevision) (workitemfixture.RecordRecycleBinEntry, error) {
	entry, err := workItemServiceForTest(repo).RestoreRecordFromRecycleBin(ctx, workItemActorForTest(actor), projectID, recordID, revision)
	if err != nil {
		return workitemfixture.RecordRecycleBinEntry{}, workItemQueryTestError(err)
	}
	return entry, nil
}

func previewWorkItemBatchUpdate(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input workitemfixture.RecordBatchUpdateInput) (store.RecordBatchUpdatePreview, error) {
	res, err := workItemServiceForTest(repo).PreviewRecordBatchUpdate(ctx, workItemActorForTest(actor), projectID, input)
	if err != nil {
		return store.RecordBatchUpdatePreview{}, workItemQueryTestError(err)
	}
	return res, nil
}

func applyWorkItemBatchUpdate(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input workitemfixture.RecordBatchUpdateInput) (store.WorkItemBatchResult, error) {
	res, err := workItemServiceForTest(repo).ApplyRecordBatchUpdate(ctx, workItemActorForTest(actor), projectID, input)
	if err != nil {
		return store.WorkItemBatchResult{}, workItemQueryTestError(err)
	}
	return res, nil
}

func previewWorkItemBatchTransition(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input store.RecordBatchTransitionInput) (store.RecordBatchUpdatePreview, error) {
	res, err := workItemServiceForTest(repo).PreviewRecordBatchTransition(ctx, workItemActorForTest(actor), projectID, input)
	if err != nil {
		return store.RecordBatchUpdatePreview{}, workItemQueryTestError(err)
	}
	return res, nil
}

func applyWorkItemBatchTransition(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input store.RecordBatchTransitionInput) (store.WorkItemBatchResult, error) {
	res, err := workItemServiceForTest(repo).ApplyRecordBatchTransition(ctx, workItemActorForTest(actor), projectID, input)
	if err != nil {
		return store.WorkItemBatchResult{}, workItemQueryTestError(err)
	}
	return res, nil
}

func previewWorkItemBatchLifecycle(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input store.RecordBatchLifecycleInput) (store.RecordBatchLifecyclePreview, error) {
	res, err := workItemServiceForTest(repo).PreviewRecordBatchLifecycle(ctx, workItemActorForTest(actor), projectID, input)
	if err != nil {
		return store.RecordBatchLifecyclePreview{}, workItemQueryTestError(err)
	}
	return res, nil
}

func applyWorkItemBatchLifecycle(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input store.RecordBatchLifecycleInput) (store.RecordBatchLifecycleResult, error) {
	res, err := workItemServiceForTest(repo).ApplyRecordBatchLifecycle(ctx, workItemActorForTest(actor), projectID, input)
	if err != nil {
		return store.RecordBatchLifecycleResult{}, workItemQueryTestError(err)
	}
	return res, nil
}

func previewWorkItemNodeIntentBatch(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input store.RecordBatchNodeActionInput) (store.RecordBatchUpdatePreview, error) {
	res, err := workItemServiceForTest(repo).PreviewRecordNodeIntentBatch(ctx, workItemActorForTest(actor), projectID, input)
	if err != nil {
		return store.RecordBatchUpdatePreview{}, workItemQueryTestError(err)
	}
	return res, nil
}

func enqueueWorkItemNodeIntentBatch(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input store.RecordBatchNodeActionInput) (store.RecordNodeIntentReceipt, error) {
	res, err := workItemServiceForTest(repo).EnqueueRecordNodeIntentBatch(ctx, workItemActorForTest(actor), projectID, input)
	if err != nil {
		return store.RecordNodeIntentReceipt{}, workItemQueryTestError(err)
	}
	return res, nil
}

func readWorkItemNodeSubmissionFlow(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID string) (store.RecordNodeFlow, error) {
	res, err := workItemServiceForTest(repo).RecordNodeSubmissionFlow(ctx, workItemActorForTest(actor), projectID, recordID)
	if err != nil {
		return store.RecordNodeFlow{}, workItemQueryTestError(err)
	}
	return res, nil
}

func enqueueWorkItemNodeIntent(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID, nodeID, key string, input store.RecordNodeActionInput) (store.RecordNodeIntentReceipt, error) {
	res, err := workItemServiceForTest(repo).EnqueueRecordNodeIntent(ctx, workItemActorForTest(actor), projectID, recordID, nodeID, key, input)
	if err != nil {
		return store.RecordNodeIntentReceipt{}, workItemQueryTestError(err)
	}
	return res, nil
}

func enqueueWorkItemNodeNotificationIntent(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID, nodeID, key, token string, input store.RecordNodeActionInput) (store.RecordNodeIntentReceipt, error) {
	res, err := workItemServiceForTest(repo).EnqueueRecordNodeNotificationIntent(ctx, workItemActorForTest(actor), projectID, recordID, nodeID, key, token, input)
	if err != nil {
		return store.RecordNodeIntentReceipt{}, workItemQueryTestError(err)
	}
	return res, nil
}

func withdrawWorkItemNodeIntent(repo *store.Store, ctx context.Context, actor store.Principal, projectID, id string) (store.RecordNodeIntentReceipt, error) {
	res, err := workItemServiceForTest(repo).WithdrawRecordNodeIntent(ctx, workItemActorForTest(actor), projectID, id)
	if err != nil {
		return store.RecordNodeIntentReceipt{}, workItemQueryTestError(err)
	}
	return res, nil
}

func setWorkItemNodeAssignees(repo *store.Store, ctx context.Context, actor store.Principal, projectID, recordID, nodeID string, input store.SetRecordNodeAssigneesInput) (store.RecordNodeFlow, error) {
	res, err := workItemServiceForTest(repo).SetRecordNodeAssignees(ctx, workItemActorForTest(actor), projectID, recordID, nodeID, input)
	if err != nil {
		return store.RecordNodeFlow{}, workItemQueryTestError(err)
	}
	return res, nil
}

func runNextWorkItemNodeIntent(repo *store.Store, ctx context.Context) (bool, error) {
	worker := workitemfixture.NodeCompletion(store.DefinitionDBForTest(repo), workItemServiceForTest(repo))
	ok, err := worker.RunNextRecordNodeIntent(ctx)
	return ok, workItemQueryTestError(err)
}

func previewWorkItemWorkflowMigration(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input store.RecordWorkflowMigrationInput) (store.RecordWorkflowMigrationPreview, error) {
	res, err := workItemServiceForTest(repo).PreviewRecordWorkflowMigration(ctx, workItemActorForTest(actor), projectID, input)
	if err != nil {
		return store.RecordWorkflowMigrationPreview{}, workItemQueryTestError(err)
	}
	return res, nil
}

func applyWorkItemWorkflowMigration(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input store.RecordWorkflowMigrationInput, previewHash string) (store.RecordWorkflowMigrationResult, error) {
	res, err := workItemServiceForTest(repo).ApplyRecordWorkflowMigration(ctx, workItemActorForTest(actor), projectID, input, previewHash)
	if err != nil {
		return store.RecordWorkflowMigrationResult{}, workItemQueryTestError(err)
	}
	return store.RecordWorkflowMigrationResult{Items: fromWorkItemRecords(res.Items), Outcomes: res.Outcomes}, nil
}
