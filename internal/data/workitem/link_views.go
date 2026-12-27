package workitem

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const (
	maxRelatedViewNameRunes = 120

	recordLinkStatusLabelSQL = `COALESCE(
		(SELECT statuses.value->>'name' FROM jsonb_array_elements(flow.snapshot -> 'statuses') AS statuses(value) WHERE statuses.value->>'id' = r.status),
		(SELECT statuses.value->>'name' FROM jsonb_array_elements(config.snapshot -> 'types') AS kinds(value)
		 CROSS JOIN LATERAL jsonb_array_elements(kinds.value -> 'workflow' -> 'statuses') AS statuses(value)
		 WHERE kinds.value->>'id' = r.type_id AND statuses.value->>'id' = r.status), '')`
)

type recordLinkView struct {
	formID             string
	anchorRevision     workitembiz.WorkItemRevision
	anchorOperandState string
	counterpartTypeID  string
	definition         configmodel.ProjectDetailRelatedView
	source             configmodel.ProjectDetailRelatedViewSource
	fields             map[string]configmodel.Field
	config             configmodel.ProjectDefinition
}

type configuredDetailLinkView struct {
	boundChoices       viewsmodel.RelatedViewBindings
	currentChoices     viewsmodel.RelatedViewBindings
	formID             string
	anchorRevision     workitembiz.WorkItemRevision
	anchorTitle        string
	anchorOperandState string
	definition         configmodel.ProjectDetailRelatedView
	config             configmodel.ProjectDefinition
	anchorType         configmodel.ProjectWorkItemType
}

func recordLinkViewUnavailable() error {
	return missing("record_link_view_not_found", "当前详情表单中没有此关联视图")
}

func validRelatedViewSource(viewID, sourceID string) bool {
	return (viewID == "" && sourceID == "") || (workitembiz.ConfigIdentifier.MatchString(viewID) && workitembiz.ConfigIdentifier.MatchString(sourceID))
}

func (view configuredDetailLinkView) source(sourceID string) (configmodel.ProjectDetailRelatedViewSource, error) {
	for _, source := range view.definition.Sources {
		if source.ID == sourceID {
			return source, nil
		}
	}
	return configmodel.ProjectDetailRelatedViewSource{}, recordLinkViewUnavailable()
}

func relatedViewEndpoint(source configmodel.ProjectDetailRelatedViewSource, relation configmodel.Relation) (string, string) {
	if source.Direction == recordLinkInbound {
		return relation.TargetTypeID, relation.SourceTypeID
	}
	return relation.SourceTypeID, relation.TargetTypeID
}

func isRelatedViewAggregateColumn(column configmodel.ProjectRelatedViewColumn) bool {
	return column.Kind == "aggregate"
}

func resolveProjectRelatedViewAggregateColumns(view configmodel.ProjectDetailRelatedView, anchorTypeID string,
	relations map[string]configmodel.Relation, fields map[string]configmodel.ProjectAggregateField) (configmodel.ProjectDetailRelatedView, error) {
	if !slices.ContainsFunc(view.Columns, isRelatedViewAggregateColumn) {
		return view, nil
	}
	view.Columns = slices.Clone(view.Columns)
	for i, column := range view.Columns {
		if column.Kind != "aggregate" {
			continue
		}
		field, exists := fields[column.AggregateFieldID]
		if !exists {
			return configmodel.ProjectDetailRelatedView{}, invalid("invalid_project_aggregate_field_reference", "关联视图须引用当前配置中已定义的聚合字段")
		}
		mappings := make([]configmodel.ProjectRelatedViewColumnMapping, 0, len(view.Sources))
		for _, source := range view.Sources {
			mapping := aggregateColumnMapping(source, anchorTypeID, relations[source.RelationID], field.Mappings)
			if mapping.SourceID != "" {
				mappings = append(mappings, mapping)
			}
		}
		if len(mappings) == 0 {
			return configmodel.ProjectDetailRelatedView{}, invalid("invalid_project_aggregate_field_reference", "关联视图的聚合字段须至少匹配一个来源")
		}
		view.Columns[i] = configmodel.ProjectRelatedViewColumn{Kind: "field", ID: field.ID, Name: field.Name, FieldKind: field.FieldKind, Mappings: mappings}
	}
	return view, nil
}

func aggregateColumnMapping(source configmodel.ProjectDetailRelatedViewSource, anchorTypeID string, relation configmodel.Relation,
	mappings []configmodel.ProjectAggregateFieldMapping) configmodel.ProjectRelatedViewColumnMapping {
	if source.CrossSpaceFieldID != "" {
		for _, mapping := range mappings {
			if mapping.AnchorTypeID == anchorTypeID && mapping.CrossSpaceFieldID == source.CrossSpaceFieldID {
				return configmodel.ProjectRelatedViewColumnMapping{SourceID: source.ID, FieldKey: mapping.FieldKey}
			}
		}
		return configmodel.ProjectRelatedViewColumnMapping{}
	}
	counterpart := source.TypeID
	if counterpart == "" {
		_, counterpart = relatedViewEndpoint(source, relation)
	}
	for _, mapping := range mappings {
		if mapping.TypeID == counterpart {
			return configmodel.ProjectRelatedViewColumnMapping{SourceID: source.ID, FieldID: mapping.FieldID}
		}
	}
	return configmodel.ProjectRelatedViewColumnMapping{}
}

// findConfiguredDetailLinkView resolves a related view of the anchor's detail
// form. Reads of an archived anchor pass includeArchived; writes never do.
func findConfiguredDetailLinkView(ctx context.Context, access recordAccess, recordID string, revision int64, viewID string, includeArchived bool) (configuredDetailLinkView, error) {
	config, err := loadProjectDefinition(ctx, access.tx, access.actor.TenantID(), access.projectID, revision)
	if err != nil {
		return configuredDetailLinkView{}, err
	}
	lifecycle := recordReadLifecycle(!includeArchived)
	record, err := lookupLinkRecordWithLifecycle(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID, lifecycle)
	if err != nil {
		return configuredDetailLinkView{}, err
	}
	kind, err := configuredProjectType(config, record.TypeID)
	if err != nil {
		return configuredDetailLinkView{}, err
	}
	formID, err := access.facts.detailFormID(ctx, access.tx, access.actor.TenantID(), access.projectID, kind, access.memberID(), workitembiz.Record{ID: record.ID, BusinessLineID: record.BusinessLineID, RoleAssignments: record.RoleAssignments})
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
					relations := indexBy(config.Relations, func(relation configmodel.Relation) string { return relation.ID })
					aggregates := indexBy(config.AggregateFields, func(field configmodel.ProjectAggregateField) string { return field.ID })
					view, err = resolveProjectRelatedViewAggregateColumns(view, kind.ID, relations, aggregates)
					if err != nil {
						return configuredDetailLinkView{}, fmt.Errorf("resolve published related view aggregate columns: %w", err)
					}
				}
				anchorRevision, err := access.workItemRevision(ctx, recordID, lifecycle)
				if err != nil {
					return configuredDetailLinkView{}, err
				}
				view, operandState, err := resolveRelatedViewAnchorOperands(ctx, access, record, anchorRevision, view)
				if err != nil {
					return configuredDetailLinkView{}, err
				}
				resolved := configuredDetailLinkView{
					formID: formID, anchorRevision: anchorRevision, anchorTitle: record.Title, anchorOperandState: operandState,
					definition: view, config: config, anchorType: kind,
				}
				if err := resolved.pinRelatedColumns(ctx, access); err != nil {
					return configuredDetailLinkView{}, err
				}
				if err := resolved.pinLocalRelatedDefaults(ctx, access); err != nil {
					return configuredDetailLinkView{}, err
				}
				return resolved, nil
			}
		}
	}
	return configuredDetailLinkView{}, recordLinkViewUnavailable()
}

func resolveRecordLinkView(ctx context.Context, access recordAccess, recordID string, revision int64, viewID, sourceID string, includeArchived bool) (*recordLinkView, error) {
	configured, err := findConfiguredDetailLinkView(ctx, access, recordID, revision, viewID, includeArchived)
	if err != nil {
		return nil, err
	}
	source, err := configured.source(sourceID)
	if err != nil {
		return nil, err
	}
	return projectConfiguredLocalLinkView(configured, source)
}

func projectConfiguredLocalLinkView(configured configuredDetailLinkView, source configmodel.ProjectDetailRelatedViewSource) (*recordLinkView, error) {
	config := configured.config
	if source.CrossSpaceFieldID != "" || source.TypeID != "" {
		return nil, recordLinkViewUnavailable()
	}
	relationIndex := slices.IndexFunc(config.Relations, func(relation configmodel.Relation) bool { return relation.ID == source.RelationID })
	if relationIndex < 0 {
		return nil, recordLinkViewUnavailable()
	}
	_, counterpart := relatedViewEndpoint(source, config.Relations[relationIndex])
	return projectLocalDetailReadScope(configured, source, counterpart)
}

func projectLocalDetailReadScope(configured configuredDetailLinkView, source configmodel.ProjectDetailRelatedViewSource, typeID string) (*recordLinkView, error) {
	config := configured.config
	counterpartKind, err := configuredProjectType(config, typeID)
	if err != nil {
		return nil, err
	}
	return &recordLinkView{formID: configured.formID, anchorRevision: configured.anchorRevision, counterpartTypeID: typeID,
		anchorOperandState: configured.anchorOperandState, definition: configured.definition, source: source,
		fields: projectTypeFields(config, counterpartKind), config: config}, nil
}

func relatedViewColumnMapping(column configmodel.ProjectRelatedViewColumn, sourceID string) configmodel.ProjectRelatedViewColumnMapping {
	for _, mapping := range column.Mappings {
		if mapping.SourceID == sourceID {
			return mapping
		}
	}
	return configmodel.ProjectRelatedViewColumnMapping{}
}

func projectRecordLinkView(ctx context.Context, access recordAccess, view recordLinkView, items []workitembiz.RecordLinkItem) ([]RecordLinkViewColumn, error) {
	var fieldIDs []string
	columnIDs := make(map[string][]string)
	var withStatus bool
	for _, column := range view.definition.Columns {
		switch column.Kind {
		case "field":
			id := relatedViewColumnMapping(column, view.source.ID).FieldID
			if id == "" {
				continue
			}
			if len(columnIDs[id]) == 0 {
				fieldIDs = append(fieldIDs, id)
			}
			columnIDs[id] = append(columnIDs[id], column.ID)
		case "status":
			withStatus = true
		}
	}
	position := make(map[string]int, len(items))
	recordIDs := make([]string, 0, len(items))
	for index, item := range items {
		position[item.Record.ID] = index
		recordIDs = append(recordIDs, item.Record.ID)
	}
	if withStatus && len(recordIDs) > 0 {
		if err := projectRecordLinkStatusLabels(ctx, access, items, recordIDs, position); err != nil {
			return nil, err
		}
	}
	visible := map[string]bool{}
	if len(fieldIDs) > 0 && len(recordIDs) > 0 {
		rows, err := access.tx.QueryContext(ctx, `
			SELECT r.id, field.id, r.attributes -> field.id
			FROM records r
			JOIN field_defs field ON (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = ANY($3::uuid[])
				AND field.id = ANY($6::text[]) AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(4), authzsql.Param(5)),
			access.actor.TenantID(), access.projectID, recordIDs, access.memberID(), access.admin, fieldIDs)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var recordID, fieldID string
			var payload []byte
			if err := rows.Scan(&recordID, &fieldID, &payload); err != nil {
				return nil, err
			}
			visible[fieldID] = true
			if len(payload) > 0 {
				record := &items[position[recordID]].Record
				if record.Values == nil {
					record.Values = map[string]json.RawMessage{}
				}
				for _, columnID := range columnIDs[fieldID] {
					record.Values[columnID] = json.RawMessage(payload)
				}
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	columns := make([]RecordLinkViewColumn, 0, len(view.definition.Columns))
	for _, input := range view.definition.Columns {
		column := RecordLinkViewColumn{Kind: input.Kind}
		if input.Kind == "field" {
			id := relatedViewColumnMapping(input, view.source.ID).FieldID
			field, exists := view.fields[id]
			if !visible[id] || !exists {
				continue
			}
			column.Field = &RecordLinkViewField{ID: input.ID, Name: input.Name, Kind: field.Kind, Options: field.Options}
		}
		columns = append(columns, column)
	}
	return columns, nil
}

func projectRecordLinkStatusLabels(ctx context.Context, access recordAccess, items []workitembiz.RecordLinkItem, recordIDs []string, position map[string]int) error {
	rows, err := access.tx.QueryContext(ctx, `SELECT r.id, `+recordLinkStatusLabelSQL+` FROM records r
		JOIN project_config_revisions config ON (config.tenant_id, config.project_id, config.revision) = (r.tenant_id, r.project_id, r.config_revision)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = ANY($3::uuid[])`,
		access.actor.TenantID(), access.projectID, recordIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var recordID, label string
		if err := rows.Scan(&recordID, &label); err != nil {
			return err
		}
		items[position[recordID]].Record.StatusLabel = label
	}
	return rows.Err()
}

func supportsRelatedViewAnchorKind(kind string) bool {
	switch kind {
	case "text", "number", "percentage", "boolean", "date", "url":
		return true
	default:
		return false
	}
}

func visitRelatedViewLocalAnchorOperands(filter *RecordQueryFilter, visit func(*RecordQueryFilter)) {
	if filter == nil {
		return
	}
	if filter.AnchorFieldID != "" {
		visit(filter)
	}
	for i := range filter.All {
		visitRelatedViewLocalAnchorOperands(&filter.All[i], visit)
	}
	for i := range filter.Any {
		visitRelatedViewLocalAnchorOperands(&filter.Any[i], visit)
	}
}

func visitRelatedViewCrossAnchorOperands(filter *crossspacemodel.CrossSpaceRelatedViewFilter, visit func(*crossspacemodel.CrossSpaceRelatedViewFilter)) {
	if filter == nil {
		return
	}
	if filter.AnchorFieldID != "" {
		visit(filter)
	}
	for i := range filter.All {
		visitRelatedViewCrossAnchorOperands(&filter.All[i], visit)
	}
	for i := range filter.Any {
		visitRelatedViewCrossAnchorOperands(&filter.Any[i], visit)
	}
}

func relatedViewAnchorOperandIDs(sources []configmodel.ProjectDetailRelatedViewSource) []string {
	ids := make(map[string]bool)
	for _, source := range sources {
		visitRelatedViewLocalAnchorOperands(source.Filter, func(filter *RecordQueryFilter) { ids[filter.AnchorFieldID] = true })
		visitRelatedViewCrossAnchorOperands(source.CrossSpaceFilter, func(filter *crossspacemodel.CrossSpaceRelatedViewFilter) { ids[filter.AnchorFieldID] = true })
	}
	return slices.Sorted(maps.Keys(ids))
}

func resolveRelatedViewAnchorOperands(ctx context.Context, access recordAccess, record linkRecord, anchorRevision workitembiz.WorkItemRevision,
	view configmodel.ProjectDetailRelatedView,
) (configmodel.ProjectDetailRelatedView, string, error) {
	ids := relatedViewAnchorOperandIDs(view.Sources)
	if len(ids) == 0 {
		return view, "", nil
	}
	// Writes hold the project lock. Also lock tenant group grants before using
	// any protected value as a condition in the transaction.
	if access.writing && !access.admin && !access.actor.IsApplication() {
		groupRows, err := access.tx.QueryContext(ctx, `SELECT DISTINCT unnest(read_group_ids) FROM field_defs
			WHERE (tenant_id,project_id,type_id) = ($1,$2,$3) AND id = ANY($4::text[])`,
			access.actor.TenantID(), access.projectID, record.TypeID, ids)
		groups, err := scanRows(groupRows, err, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return configmodel.ProjectDetailRelatedView{}, "", err
		}
		if err := access.lockRecordVisibilityGroups(ctx, groups); err != nil {
			return configmodel.ProjectDetailRelatedView{}, "", err
		}
	}
	visible, err := readRelatedViewAnchorFieldValues(ctx, access, record.ID, ids)
	if err != nil {
		return configmodel.ProjectDetailRelatedView{}, "", err
	}
	values := make(map[string]json.RawMessage, len(visible))
	for _, item := range visible {
		if len(item.value) == 0 || recordValueCleared(item.value) || !supportsRelatedViewAnchorKind(item.kind) {
			continue
		}
		if _, _, err := configengine.RecordFilterOperand(RecordQueryFilter{Operator: "eq", Value: item.value}, configengine.RecordFilterField{Kind: item.kind}); err != nil {
			continue
		}
		if normalized, err := configengine.NormalizeRecordFilterValue(item.value); err == nil {
			values[item.id] = normalized
		}
	}
	view.Sources = slices.Clone(view.Sources)
	for i := range view.Sources {
		source := &view.Sources[i]
		source.Filter = configengine.CloneRecordFilter(source.Filter, nil)
		visitRelatedViewLocalAnchorOperands(source.Filter, func(filter *RecordQueryFilter) {
			if value := values[filter.AnchorFieldID]; value != nil {
				filter.AnchorFieldID, filter.Value = "", value
			}
		})
		source.CrossSpaceFilter = crossspacemodel.CloneRelatedViewFilter(source.CrossSpaceFilter)
		visitRelatedViewCrossAnchorOperands(source.CrossSpaceFilter, func(filter *crossspacemodel.CrossSpaceRelatedViewFilter) {
			if value := values[filter.AnchorFieldID]; value != nil {
				filter.AnchorFieldID, filter.Value = "", value
			}
		})
	}
	// Only availability and caller-scoped revision enter cursor/guard state; field data never does.
	var stamp strings.Builder
	stamp.WriteString(string(anchorRevision))
	stamp.WriteByte(0)
	for _, id := range ids {
		if values[id] != nil {
			stamp.WriteByte('1')
		} else {
			stamp.WriteByte('0')
		}
	}
	return view, recordQueryChecksum([]byte(stamp.String())), nil
}

type relatedViewAnchorFieldValue struct {
	id, kind string
	value    []byte
}

func readRelatedViewAnchorFieldValues(ctx context.Context, access recordAccess, recordID string,
	ids []string) ([]relatedViewAnchorFieldValue, error) {
	rows, err := access.tx.QueryContext(ctx, `SELECT field.id, field.kind, r.attributes->field.id FROM records r
		JOIN field_defs field ON (field.tenant_id,field.project_id,field.type_id) = (r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id,r.id) = ($1,$2,$3::uuid)
		  AND field.id = ANY($6::text[]) AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(4), authzsql.Param(5)),
		access.actor.TenantID(), access.projectID, recordID, access.memberID(), access.admin, ids)
	return scanRows(rows, err, func(row scanner) (relatedViewAnchorFieldValue, error) {
		var item relatedViewAnchorFieldValue
		err := row.Scan(&item.id, &item.kind, &item.value)
		return item, err
	})
}

func validRelatedViewNameText(text string) bool {
	return text != "" && utf8.ValidString(text) && utf8.RuneCountInString(text) <= maxRelatedViewNameRunes &&
		!strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' })
}

func supportsRelatedViewNameField(kind string) bool {
	return supportsRelatedViewAnchorKind(kind) || kind == "select" || kind == "multi_select"
}

func resolveRelatedViewName(view configmodel.ProjectDetailRelatedView, title string, fieldValue func(string) string) string {
	if len(view.NameTemplate) == 0 {
		return view.Name
	}
	var name strings.Builder
	for _, part := range view.NameTemplate {
		if part.Text != "" {
			name.WriteString(part.Text)
			continue
		}
		value := title
		if !part.RecordTitle {
			value = fieldValue(part.FieldID)
		}
		if !validRelatedViewNameText(value) || strings.TrimSpace(value) == "" {
			return view.Name
		}
		name.WriteString(value)
	}
	if !validRelatedViewNameText(name.String()) {
		return view.Name
	}
	return name.String()
}

func relatedViewNameFieldValue(field configmodel.Field, raw json.RawMessage) string {
	if !supportsRelatedViewNameField(field.Kind) || len(raw) == 0 || recordValueCleared(raw) {
		return ""
	}
	if _, err := validateFieldValue(field, raw); err != nil {
		return ""
	}
	switch field.Kind {
	case "text", "date", "url":
		var value string
		_ = json.Unmarshal(raw, &value)
		return value
	case "select", "multi_select":
		ids := choiceFieldOptions(field, raw)
		labels := make([]string, 0, len(ids))
		for _, id := range ids {
			index := slices.IndexFunc(field.Options, func(option configmodel.Option) bool { return option.ID == id })
			if index < 0 || strings.TrimSpace(field.Options[index].Label) == "" {
				return ""
			}
			labels = append(labels, field.Options[index].Label)
		}
		return strings.Join(labels, ", ")
	case "percentage":
		return strings.TrimSpace(string(raw)) + "%"
	case "number", "boolean":
		return strings.TrimSpace(string(raw))
	default:
		return ""
	}
}

func readRelatedViewName(ctx context.Context, anchor crossSpaceLinkReadAnchor, view configuredDetailLinkView) (string, error) {
	var fieldIDs []string
	for _, part := range view.definition.NameTemplate {
		if part.FieldID != "" && !slices.Contains(fieldIDs, part.FieldID) {
			fieldIDs = append(fieldIDs, part.FieldID)
		}
	}
	var values map[string]string
	if len(fieldIDs) != 0 {
		visible, err := readRelatedViewAnchorFieldValues(ctx, anchor.access, anchor.ID, fieldIDs)
		if err != nil {
			return "", err
		}
		fields := projectTypeFields(view.config, view.anchorType)
		values = make(map[string]string, len(visible))
		for _, item := range visible {
			if field := fields[item.id]; field.Kind == item.kind {
				values[item.id] = relatedViewNameFieldValue(field, item.value)
			}
		}
	}
	return resolveRelatedViewName(view.definition, view.anchorTitle, func(id string) string { return values[id] }), nil
}
