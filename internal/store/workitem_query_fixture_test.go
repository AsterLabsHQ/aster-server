package store_test

import (
	"context"

	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemqueryfixture"
)

func workItemQueryTestService(repo *store.Store) *workitemqueryfixture.Service {
	return workitemqueryfixture.New(store.OpenPlatformDBForTest(repo))
}

func workItemQueryTestCaller(actor store.Principal) workitemqueryfixture.Caller {
	if actor.IsApplication() {
		bearer, err := actor.InstallationBearer()
		if err != nil {
			return workitemqueryfixture.Caller{InstallationTokenDigest: [32]byte{1}}
		}
		return workitemqueryfixture.InstallationCaller(bearer.Subject(), bearer.TokenDigest())
	}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		return workitemqueryfixture.Caller{}
	}
	return workitemqueryfixture.MemberCaller(subject)
}

func workItemQueryTestError(err error) error {
	if err == nil {
		return nil
	}
	mapped := errs.MapHTTP(err)
	if !mapped.Internal && mapped.Code != "" {
		return &store.Error{
			Status:  mapped.Status,
			Code:    mapped.Code,
			Message: mapped.Message,
		}
	}
	return err
}

func toWorkItemFilter(in *store.RecordQueryFilter) *workitemqueryfixture.RecordQueryFilter {
	if in == nil {
		return nil
	}
	out := workitemqueryfixture.RecordQueryFilter{
		FieldID:       in.FieldID,
		Operator:      in.Operator,
		Value:         in.Value,
		AnchorFieldID: in.AnchorFieldID,
	}
	if in.All != nil {
		out.All = make([]workitemqueryfixture.RecordQueryFilter, len(in.All))
		for i := range in.All {
			out.All[i] = *toWorkItemFilter(&in.All[i])
		}
	}
	if in.Any != nil {
		out.Any = make([]workitemqueryfixture.RecordQueryFilter, len(in.Any))
		for i := range in.Any {
			out.Any[i] = *toWorkItemFilter(&in.Any[i])
		}
	}
	return &out
}

func toWorkItemBusinessLineFilter(in *store.BusinessLineFilter) *workitemqueryfixture.BusinessLineFilter {
	if in == nil {
		return nil
	}
	return &workitemqueryfixture.BusinessLineFilter{
		LineIDs:            in.LineIDs,
		RoutingKeys:        in.RoutingKeys,
		IncludeDescendants: in.IncludeDescendants,
		IncludeUnassigned:  in.IncludeUnassigned,
	}
}

func toWorkItemFormulaSort(in *store.RecordFormulaSort) *workitemqueryfixture.RecordFormulaSort {
	if in == nil {
		return nil
	}
	return &workitemqueryfixture.RecordFormulaSort{
		FieldID:   in.FieldID,
		Direction: in.Direction,
	}
}

func toWorkItemRecordQueryInput(in store.RecordQueryInput) workitemqueryfixture.RecordQueryInput {
	return workitemqueryfixture.RecordQueryInput{
		TypeIDs:               in.TypeIDs,
		StatusIDs:             in.StatusIDs,
		Search:                in.Search,
		DisplayCode:           in.DisplayCode,
		AssigneeID:            in.AssigneeID,
		BusinessLineID:        in.BusinessLineID,
		BusinessLineFilter:    toWorkItemBusinessLineFilter(in.BusinessLineFilter),
		HasNewWorkflowVersion: in.HasNewWorkflowVersion,
		ViewID:                in.ViewID,
		Filter:                toWorkItemFilter(in.Filter),
		FieldIDs:              in.FieldIDs,
		Sort:                  in.Sort,
		FormulaSort:           toWorkItemFormulaSort(in.FormulaSort),
		Limit:                 in.Limit,
		Cursor:                in.Cursor,
	}
}

func fromWorkItemRecordQueryItem(in workitemqueryfixture.RecordQueryItem) store.RecordQueryItem {
	var parent *store.RecordHierarchyParent
	if in.Parent != nil {
		parent = &store.RecordHierarchyParent{
			ID:         in.Parent.ID,
			Title:      in.Parent.Title,
			RelationID: in.Parent.RelationID,
		}
	}
	return store.RecordQueryItem{
		ID:                    in.ID,
		Parent:                parent,
		ChildCount:            in.ChildCount,
		DisplayCode:           in.DisplayCode,
		TypeID:                in.TypeID,
		BusinessLineID:        in.BusinessLineID,
		Title:                 in.Title,
		Status:                in.Status,
		WorkItemRevision:      store.WorkItemRevision(in.WorkItemRevision),
		Revision:              in.Revision,
		Values:                in.Values,
		AssigneeIDs:           in.AssigneeIDs,
		CreatedAt:             in.CreatedAt,
		CanEdit:               in.CanEdit,
		HasNewWorkflowVersion: in.HasNewWorkflowVersion,
	}
}

func queryRecords(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input store.RecordQueryInput) (store.RecordQueryPage, error) {
	page, err := workItemQueryTestService(repo).QueryRecords(ctx, workItemQueryTestCaller(actor), projectID, toWorkItemRecordQueryInput(input))
	if err != nil {
		return store.RecordQueryPage{}, workItemQueryTestError(err)
	}
	items := make([]store.RecordQueryItem, len(page.Items))
	for i, item := range page.Items {
		items[i] = fromWorkItemRecordQueryItem(item)
	}
	return store.RecordQueryPage{
		Items:          items,
		NextCursor:     page.NextCursor,
		ConfigRevision: page.ConfigRevision,
		ViewRevision:   store.ProjectViewReadRevision(page.ViewRevision),
	}, nil
}

func queryRecordsAcrossProjects(repo *store.Store, ctx context.Context, actor store.Principal, input workitemqueryfixture.CrossProjectRecordQueryInput) (workitemqueryfixture.CrossProjectRecordQueryPage, error) {
	page, err := workItemQueryTestService(repo).QueryRecordsAcrossProjects(ctx, workItemQueryTestCaller(actor), input)
	if err != nil {
		return workitemqueryfixture.CrossProjectRecordQueryPage{}, workItemQueryTestError(err)
	}
	return page, nil
}

type recordExportInput struct {
	RecordIDs       []string
	Query           *store.RecordQueryInput
	Columns         []string
	OmitUnavailable bool
	Format          string
	Importable      bool
}

func toWorkItemRecordQueryInputPtr(in *store.RecordQueryInput) *workitemqueryfixture.RecordQueryInput {
	if in == nil {
		return nil
	}
	converted := toWorkItemRecordQueryInput(*in)
	return &converted
}

func exportRecords(repo *store.Store, ctx context.Context, actor store.Principal, projectID string, input recordExportInput) (store.RecordExportResult, error) {
	res, err := workItemQueryTestService(repo).ExportRecords(ctx, workItemQueryTestCaller(actor), projectID, workitemqueryfixture.RecordExportInput{
		RecordIDs:       input.RecordIDs,
		Query:           toWorkItemRecordQueryInputPtr(input.Query),
		Columns:         input.Columns,
		OmitUnavailable: input.OmitUnavailable,
		Format:          input.Format,
		Importable:      input.Importable,
	})
	if err != nil {
		return store.RecordExportResult{}, workItemQueryTestError(err)
	}
	return store.RecordExportResult{
		CSV:         res.CSV,
		Content:     res.Content,
		ContentType: res.ContentType,
		Filename:    res.Filename,
		Count:       res.Count,
	}, nil
}
