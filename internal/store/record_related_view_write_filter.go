package store

import (
	"context"
	"database/sql"
)

func requireLocalRelatedViewWriteFilter(ctx context.Context, access recordAccess, anchorID string, configRevision int64, viewID string, recordIDs []string) error {
	view, err := findConfiguredDetailLinkView(ctx, access, anchorID, configRevision, viewID)
	if err != nil {
		return err
	}
	if !hasRelatedViewWriteFilter(view.definition) {
		return nil
	}
	record, err := loadCrossSpaceLinkRecord(ctx, access.tx, access.actor.TenantID, access.projectID, anchorID)
	if err != nil {
		return err
	}
	anchor := crossSpaceLinkReadAnchor{crossSpaceLinkRecord: record, access: access, configRevision: configRevision}
	targets := make([]RelatedViewAttachTarget, len(recordIDs))
	for i, id := range recordIDs {
		targets[i] = RelatedViewAttachTarget{ProjectID: access.projectID, RecordID: id}
	}
	return requireRelatedViewWriteFilter(ctx, anchor, view, targets)
}

func requireCrossSpaceRelatedViewWriteFilter(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID, viewID string, targets []RelatedViewAttachTarget) error {
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, projectID, recordID)
	if err != nil {
		return err
	}
	anchor.access.writing = true
	view, err := findConfiguredDetailLinkView(ctx, anchor.access, recordID, anchor.configRevision, viewID)
	if err != nil {
		return err
	}
	return requireRelatedViewWriteFilter(ctx, anchor, view, targets)
}

func hasRelatedViewWriteFilter(view ProjectDetailRelatedView) bool {
	return view.Collaborators != nil || (view.DefaultOperations != nil && view.DefaultOperations.Filter != nil)
}

func requireRelatedViewWriteFilter(ctx context.Context, anchor crossSpaceLinkReadAnchor, view configuredDetailLinkView, targets []RelatedViewAttachTarget) error {
	settings, err := readRecordRelatedViewSettings(ctx, anchor, view)
	if err != nil {
		return err
	}
	effective := effectiveRecordRelatedViewOperations(settings, view.definition)
	if effective == nil || effective.Filter == nil {
		return nil
	}
	if anchor.access.actor.IsApplication() {
		if err := appInstallationAccess(ctx, anchor.access.tx, anchor.access.actor, ApplicationScopeWorkItemsRead, false); err != nil {
			return err
		}
	}
	sources, _, err := resolveDetailRelatedSources(ctx, anchor, view)
	if err != nil {
		return err
	}
	// Check the staged result with the same source order and field permissions
	// as the view itself. Existing edges from other sources can affect the value
	// that wins a logical column for the same work item.
	query := newRelatedViewSQL(anchor)
	candidates, err := query.candidates(sources, targets)
	if err != nil {
		return err
	}
	statement, err := query.matchedRelatedViewRows(candidates, view.definition.Columns, effective.Filter)
	if err != nil {
		return err
	}
	var matches int
	if err := anchor.access.tx.QueryRowContext(ctx, "SELECT count(*) FROM ("+statement+") matched", query.args...).Scan(&matches); err != nil {
		return err
	}
	if matches != len(targets) {
		return conflict("related_view_saved_filter_mismatch", "工作项不符合关联视图当前的共享筛选条件，或当前身份无权读取筛选字段")
	}
	return nil
}

func (query *relatedViewSQL) matchedRelatedViewRows(candidates string, definitions []ProjectRelatedViewColumn, filter *RecordQueryFilter) (string, error) {
	operations := RecordRelatedViewOperations{Filter: filter}
	columns, err := recordRelatedViewOperationsColumns(operations, configuredRelatedViewColumns(definitions))
	if err != nil {
		return "", err
	}
	statement := query.mappedCandidates(candidates, columns, definitions)
	byID := indexBy(columns, func(column relatedViewOperationColumn) string { return column.id })
	predicate, err := relatedViewMappedFilter(*filter, byID, query.bind)
	if err != nil {
		return "", err
	}
	return statement + " SELECT project_id,id FROM mapped_values WHERE " + predicate, nil
}
