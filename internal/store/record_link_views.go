package store

import (
	"context"
	"fmt"
	"slices"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/crossspacekit"
)

type RecordLinkViewColumn = crossspacekit.RecordLinkViewColumn
type RecordLinkViewField = crossspacekit.RecordLinkViewField

type recordLinkView struct {
	formID             string
	anchorRevision     WorkItemRevision
	anchorOperandState string
	counterpartTypeID  string
	definition         ProjectDetailRelatedView
	source             ProjectDetailRelatedViewSource
	fields             map[string]Field
}

func (view *recordLinkView) filterPredicate(bind func(any) string) (string, error) {
	return view.filterPredicateWithReadAccess(bind, authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4)))
}

func (view *recordLinkView) filterPredicateWithReadAccess(bind func(any) string, readableSQL string) (string, error) {
	workflow := view.workflowPredicate(bind)
	fields, err := view.fieldFilterPredicateWithReadAccess(bind, readableSQL)
	return workflow + fields, err
}

func (view *recordLinkView) workflowPredicate(bind func(any) string) string {
	if view == nil {
		return ""
	}
	return relatedViewSourceWorkflowSQL(view.source.WorkflowIDs, "r", bind)
}

func (view *recordLinkView) fieldFilterPredicateWithReadAccess(bind func(any) string, readableSQL string) (string, error) {
	if view == nil || view.source.Filter == nil {
		return "", nil
	}
	filter := view.source.Filter
	fields := make(map[string]recordFilterField)
	for _, id := range collectRecordFilterFields(*filter, nil) {
		field := view.fields[id]
		fields[id] = relatedViewFilterField(field.Kind, field.Options)
	}
	statement, err := recordFilterPredicateWithReadAccess(*filter, fields, bind, readableSQL)
	if err != nil {
		return "", err
	}
	return " AND " + statement, nil
}

type configuredDetailLinkView struct {
	formID             string
	anchorRevision     WorkItemRevision
	anchorTitle        string
	anchorOperandState string
	definition         ProjectDetailRelatedView
	config             ProjectDefinition
	anchorType         ProjectWorkItemType
}

func recordLinkViewUnavailable() error {
	return missing("record_link_view_not_found", "当前详情表单中没有此关联视图")
}

func validRelatedViewSource(viewID, sourceID string) bool {
	return (viewID == "" && sourceID == "") || (configIdentifier.MatchString(viewID) && configIdentifier.MatchString(sourceID))
}

func (view configuredDetailLinkView) source(sourceID string) (ProjectDetailRelatedViewSource, error) {
	for _, source := range view.definition.Sources {
		if source.ID == sourceID {
			return source, nil
		}
	}
	return ProjectDetailRelatedViewSource{}, recordLinkViewUnavailable()
}

func findConfiguredDetailLinkView(ctx context.Context, access recordAccess, recordID string, revision int64, viewID string) (configuredDetailLinkView, error) {
	definition, err := loadProjectDefinition(ctx, access.tx, access.actor.TenantID, access.projectID, revision)
	if err != nil {
		return configuredDetailLinkView{}, err
	}
	record, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
	if err != nil {
		return configuredDetailLinkView{}, err
	}
	config := definition
	kind, err := configuredProjectType(config, record.TypeID)
	if err != nil {
		return configuredDetailLinkView{}, err
	}
	formID, err := readRecordDetailFormID(ctx, access.tx, access.actor.TenantID, access.projectID, kind, access.memberID(), record)
	if err != nil {
		return configuredDetailLinkView{}, err
	}
	form := definitionRecordForm(config, formID)
	if form == nil || form.DetailLayout == nil {
		return configuredDetailLinkView{}, recordLinkViewUnavailable()
	}
	for _, tab := range form.DetailLayout.Tabs {
		for _, view := range tab.RelatedViews {
			if view.ID == viewID {
				if slices.ContainsFunc(view.Columns, isRelatedViewAggregateColumn) {
					relations := indexBy(config.Relations, func(relation Relation) string { return relation.ID })
					view, err = resolveProjectRelatedViewAggregateColumns(view, kind.ID, relations, projectAggregateFieldsByID(config.AggregateFields))
					if err != nil {
						return configuredDetailLinkView{}, fmt.Errorf("resolve published related view aggregate columns: %w", err)
					}
				}
				view, operandState, err := resolveRelatedViewAnchorOperands(ctx, access, record, view)
				if err != nil {
					return configuredDetailLinkView{}, err
				}
				anchorRevision, err := access.workItemRevision(ctx, recordID, authzsql.Active)
				if err != nil {
					return configuredDetailLinkView{}, err
				}
				return configuredDetailLinkView{
					formID: formID, anchorRevision: anchorRevision, anchorTitle: record.Title, anchorOperandState: operandState,
					definition: view, config: config, anchorType: kind,
				}, nil
			}
		}
	}
	return configuredDetailLinkView{}, recordLinkViewUnavailable()
}

func resolveRecordLinkView(ctx context.Context, access recordAccess, recordID string, revision int64, viewID, sourceID string) (*recordLinkView, error) {
	configured, err := findConfiguredDetailLinkView(ctx, access, recordID, revision, viewID)
	if err != nil {
		return nil, err
	}
	source, err := configured.source(sourceID)
	if err != nil {
		return nil, err
	}
	return projectConfiguredLocalLinkView(configured, source)
}

func projectConfiguredLocalLinkView(configured configuredDetailLinkView, source ProjectDetailRelatedViewSource) (*recordLinkView, error) {
	config := configured.config
	if source.CrossSpaceFieldID != "" || source.TypeID != "" {
		return nil, recordLinkViewUnavailable()
	}
	relationIndex := slices.IndexFunc(config.Relations, func(relation Relation) bool { return relation.ID == source.RelationID })
	if relationIndex < 0 {
		return nil, recordLinkViewUnavailable()
	}
	_, counterpart := relatedViewEndpoint(source, config.Relations[relationIndex])
	return projectLocalDetailReadScope(configured, source, counterpart)
}

func projectLocalDetailReadScope(configured configuredDetailLinkView, source ProjectDetailRelatedViewSource, typeID string) (*recordLinkView, error) {
	config := configured.config
	counterpartKind, err := configuredProjectType(config, typeID)
	if err != nil {
		return nil, err
	}
	return &recordLinkView{formID: configured.formID, anchorRevision: configured.anchorRevision, counterpartTypeID: typeID,
		anchorOperandState: configured.anchorOperandState, definition: configured.definition, source: source, fields: projectTypeFields(config, counterpartKind)}, nil
}

const recordLinkStatusLabelSQL = `COALESCE(
			(SELECT statuses.value->>'name' FROM jsonb_array_elements(flow.snapshot -> 'statuses') AS statuses(value) WHERE statuses.value->>'id' = r.status),
			(SELECT statuses.value->>'name' FROM jsonb_array_elements(config.snapshot -> 'types') AS kinds(value)
			 CROSS JOIN LATERAL jsonb_array_elements(kinds.value -> 'workflow' -> 'statuses') AS statuses(value)
			 WHERE kinds.value->>'id' = r.type_id AND statuses.value->>'id' = r.status), '')`
