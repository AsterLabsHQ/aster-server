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

func readWorkItemArchivedRecords(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, query store.RecordPageQuery) (store.ArchivedRecordPage, error) {
	page, err := workItemServiceForTest(repo).ArchivedRecords(ctx, workItemActorForTest(actor), projectID, query)
	if err != nil {
		return store.ArchivedRecordPage{}, workItemQueryTestError(err)
	}
	return store.ArchivedRecordPage{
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
