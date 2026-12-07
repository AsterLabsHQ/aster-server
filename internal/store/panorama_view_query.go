package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

type PanoramaViewItem struct {
	Project        *Project              `json:"project,omitempty"`
	ProjectID      string                `json:"projectId,omitempty"`
	SpaceName      string                `json:"spaceName"`
	TypeName       string                `json:"typeName"`
	StatusName     string                `json:"statusName,omitempty"`
	StatusCategory string                `json:"statusCategory,omitempty"`
	GroupValue     *string               `json:"groupValue,omitempty"`
	Record         WorkItemQuerySnapshot `json:"record"`
	DisplayValues  map[string]string     `json:"displayValues,omitempty"`
}

type panoramaQuerySource struct {
	source               PanoramaViewSource
	access               recordAccess
	fixedViewID          string
	projectViewCriteria  *projectViewMetricCriteria
	boardFilters         *MetricBoardFilters
	detailMetricScope    *recordDetailMetricScope
	mappedViewFilter     *panoramaMetricViewFilter
	project              Project
	spaceName            string
	typeName             string
	configRevision       int64
	mappings             []panoramaQueryColumn
	catalogFields        []Field
	operationsDisallowed bool
	typeUnrestricted     bool
	teamWorkloadEnabled  bool
	workloadNodeIDs      []string
	overallSchedule      *WorkItemOverallSchedule
	isTask               bool
}

type panoramaQueryColumn struct {
	id    string
	field Field
}

func loadPanoramaQuerySources(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView, includeProject bool) ([]panoramaQuerySource, error) {
	catalog, err := loadPanoramaSourceCatalog(ctx, tx, actor, view.Sources, includeProject)
	if err != nil {
		return nil, err
	}
	return panoramaQuerySourcesFromCatalog(view, catalog, includeProject), nil
}

func panoramaQuerySourcesFromCatalog(view PanoramaView, catalog []panoramaSourceCatalogEntry, includeProject bool) []panoramaQuerySource {
	type fieldMapping struct{ columnID, fieldID string }
	mappingsBySource := make(map[[2]string][]fieldMapping, len(catalog))
	for _, column := range view.Columns {
		for _, mapping := range column.Mappings {
			key := [2]string{mapping.ProjectID, mapping.TypeID}
			mappingsBySource[key] = append(mappingsBySource[key], fieldMapping{columnID: column.ID, fieldID: mapping.FieldID})
		}
	}
	sources := make([]panoramaQuerySource, 0, len(catalog))
	for _, metadata := range catalog {
		source, kind := metadata.source, metadata.kind
		entry := panoramaQuerySource{source: source, access: metadata.access, configRevision: metadata.revision, typeName: kind.Name,
			operationsDisallowed: kind.Visibility == participantsRecordVisibility || len(kind.ReadGroupIDs) != 0,
			typeUnrestricted:     entityTypeUnrestricted(kind),
			teamWorkloadEnabled:  kind.ActionPolicy != nil && kind.ActionPolicy.TeamWorkload != nil,
			overallSchedule:      kind.OverallSchedule, isTask: kind.IsTask, catalogFields: kind.Fields}
		if view.Scope == viewScopeFixed {
			entry.fixedViewID = view.ID
		}
		if includeProject {
			entry.project, entry.spaceName = metadata.project, metadata.spaceName
		}
		fields := indexBy(kind.Fields, func(field Field) string { return field.ID })
		for _, mapping := range mappingsBySource[[2]string{source.ProjectID, source.TypeID}] {
			field, exists := fields[mapping.fieldID]
			if exists && panoramaFieldKind(field) == view.ColumnKinds[mapping.columnID] {
				entry.mappings = append(entry.mappings, panoramaQueryColumn{id: mapping.columnID, field: field})
			}
		}
		sources = append(sources, entry)
	}
	return sources
}

func newPanoramaCandidateQuery(source panoramaQuerySource, argOffset int) *recordQueryStatement {
	query := newRecordQueryStatementWithVisibility(source.access, argOffset, source.typeUnrestricted)
	if source.fixedViewID != "" {
		query.predicates = append(query.predicates, `EXISTS (SELECT 1 FROM panorama_view_records pinned
			WHERE (pinned.tenant_id, pinned.view_id, pinned.project_id, pinned.record_id) =
			(r.tenant_id, `+query.bind(source.fixedViewID)+`, r.project_id, r.id))`)
	}
	return query
}

// Record metrics and object parents must start from the same authorized source.
func (source panoramaQuerySource) addRecordCriteria(ctx context.Context, query *recordQueryStatement, input RecordQueryInput) error {
	if source.boardFilters != nil {
		addMetricBoardRecordCriteria(*source.boardFilters, source.source, query)
	}
	if source.detailMetricScope != nil {
		source.detailMetricScope.addRecordCriteria(query)
	}
	input.TypeIDs, input.Filter = []string{source.source.TypeID}, source.source.Filter
	if criteria := source.projectViewCriteria; criteria != nil {
		if criteria.formulaIDs != nil {
			query.predicates = append(query.predicates, "r.id = ANY("+query.bind(*criteria.formulaIDs)+"::uuid[])")
			return nil
		}
		return query.addCriteria(ctx, source.access, input, criteria.view)
	}
	if err := query.addCriteria(ctx, source.access, input, SavedView{}); err != nil {
		return err
	}
	if source.mappedViewFilter != nil {
		return source.addMappedMetricFilter(query, source.mappedViewFilter)
	}
	return nil
}

func panoramaDisplayValue(field Field, value json.RawMessage) (string, bool) {
	if (field.Kind == "number" || field.Kind == "percentage") && len(value) > 0 &&
		(value[0] == '-' || (value[0] >= '0' && value[0] <= '9')) {
		return string(value), true
	}
	return panoramaOptionLabel(field, value)
}

func panoramaOptionLabel(field Field, value json.RawMessage) (string, bool) {
	var ids []string
	switch field.Kind {
	case "select":
		var id string
		if err := json.Unmarshal(value, &id); err != nil || id == "" {
			return "", false
		}
		ids = []string{id}
	case "multi_select":
		if err := json.Unmarshal(value, &ids); err != nil || len(ids) == 0 {
			return "", false
		}
	default:
		return "", false
	}
	options := indexBy(field.Options, func(option Option) string { return option.ID })
	labels := make([]string, 0, len(ids))
	for _, id := range ids {
		option, exists := options[id]
		if !exists {
			return "", false
		}
		labels = append(labels, option.Label)
	}
	return strings.Join(labels, "、"), true
}
