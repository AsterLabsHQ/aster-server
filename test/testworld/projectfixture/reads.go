package projectfixture

import (
	"context"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

// ProjectRecords collects the visible pages for assertions about a test project.
func (w *World) ProjectRecords(ctx context.Context, actor workitembiz.Actor, projectID string) ([]workitemquery.RecordQueryItem, error) {
	var records []workitemquery.RecordQueryItem
	caller := workitemquery.MemberCaller(actor.Subject)
	input := workitemquery.RecordQueryInput{Limit: 100, Sort: "created_asc"}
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
func (w *World) ProjectLinks(ctx context.Context, actor workitembiz.Actor, projectID string, records []workitemquery.RecordQueryItem) ([]workitembiz.Link, error) {
	var links []workitembiz.Link
	for _, record := range records {
		input := workitembiz.RecordLinkQueryInput{Limit: 100, Direction: "outbound"}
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
