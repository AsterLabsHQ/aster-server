package projectfixture

import (
	"context"

	queryworkitem "ones.local/backend/internal/app/query/workitem"
	"ones.local/backend/internal/domain/workitem"
)

// ProjectRecords collects the visible pages for assertions about a test project.
func (w *World) ProjectRecords(ctx context.Context, actor workitem.Actor, projectID string) ([]queryworkitem.RecordQueryItem, error) {
	var records []queryworkitem.RecordQueryItem
	caller := queryworkitem.MemberCaller(actor.Subject)
	input := queryworkitem.RecordQueryInput{Limit: 100, Sort: "created_asc"}
	for {
		page, err := w.WorkItemQuery.QueryRecords(ctx, caller, projectID, input)
		if err != nil {
			return nil, err
		}
		records = append(records, page.Items...)
		if page.NextCursor == "" {
			return records, nil
		}
		input.Cursor = page.NextCursor
	}
}

// ProjectLinks collects the outbound link pages for the supplied visible records.
func (w *World) ProjectLinks(ctx context.Context, actor workitem.Actor, projectID string, records []queryworkitem.RecordQueryItem) ([]workitem.Link, error) {
	var links []workitem.Link
	for _, record := range records {
		input := workitem.RecordLinkQueryInput{Limit: 100, Direction: "outbound"}
		for {
			page, err := w.WorkItems.ListRecordLinks(ctx, actor, projectID, record.ID, input)
			if err != nil {
				return nil, err
			}
			for _, item := range page.Items {
				links = append(links, item.Link)
			}
			if page.NextCursor == "" {
				break
			}
			input.Cursor = page.NextCursor
		}
	}
	return links, nil
}
