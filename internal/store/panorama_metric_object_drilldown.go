package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"ones.local/backend/internal/authzsql"
)

type PanoramaMetricObjectItem struct {
	Kind             string  `json:"kind"`
	ID               string  `json:"id"`
	ParentRecordID   string  `json:"parentRecordId"`
	Name             string  `json:"name"`
	Status           string  `json:"status"`
	EstimatedMinutes *int    `json:"estimatedMinutes,omitempty"`
	PlannedStartDate string  `json:"plannedStartDate,omitempty"`
	PlannedDueDate   string  `json:"plannedDueDate,omitempty"`
	AllocatedMinutes *string `json:"allocatedMinutes,omitempty"`
	ActualMinutes    *int64  `json:"actualMinutes,omitempty"`
	MemberID         string  `json:"memberId,omitempty"`
	EntryCount       *int64  `json:"entryCount,omitempty"`
}

type panoramaMetricObjectKey struct {
	ProjectID string
	RecordID  string
	NodeID    string
	MemberID  string `json:",omitempty"`
}

type panoramaMetricObjectMatch struct {
	key           panoramaMetricObjectKey
	contributions *string
}

func drilldownMetricObjects[V metricViewRevision](plan panoramaMetricPlan, ctx context.Context, tx *sql.Tx, actor Principal, calendar TenantWorkCalendar, page metricDrilldownPage[V],
	keys []*string, measures []PanoramaMetricMeasure, formula bool, position panoramaViewCursor, limit int, scope, state string,
) (metricDrilldownPage[V], error) {
	objects, err := plan.loadAuthorizedObjects(ctx, tx, actor, calendar)
	if err != nil {
		return metricDrilldownPage[V]{}, err
	}
	byKey := make(map[panoramaMetricObjectKey]panoramaMetricObjectRow, len(objects))
	for _, object := range objects {
		key := panoramaMetricObjectKey{ProjectID: object.ProjectID, RecordID: object.RecordID, NodeID: object.NodeID, MemberID: object.MemberID}
		byKey[key] = object
	}
	visibleRosterObjects := ""
	if plan.teamMembers != nil {
		// Only objects surviving the current read and team predicates can
		// invalidate a page. The team roster can contain non-readable members.
		keys := make([]string, 0, len(byKey))
		for key := range byKey {
			keys = append(keys, strings.Join([]string{key.ProjectID, key.RecordID, key.NodeID, key.MemberID}, "\x00"))
		}
		slices.Sort(keys)
		encoded, err := json.Marshal(keys)
		if err != nil {
			return metricDrilldownPage[V]{}, err
		}
		visibleRosterObjects = recordQueryChecksum(encoded)
	}
	anchor := func(match panoramaMetricObjectMatch) string {
		return recordQueryChecksum([]byte(visibleRosterObjects + ":" + match.anchor(byKey[match.key], plan.input)))
	}
	matches, err := plan.selectDrilldownObjects(ctx, tx, objects, keys, measures, formula)
	if err != nil {
		return metricDrilldownPage[V]{}, err
	}
	stale := func() error {
		return conflict("stale_query_cursor", "分页位置已变更，请从首屏重新加载")
	}
	if position.ID != "" {
		found := false
		for i, match := range matches {
			if match.key.ProjectID != position.ProjectID || match.id() != position.ID {
				continue
			}
			if anchor(match) != position.Anchor {
				return metricDrilldownPage[V]{}, stale()
			}
			matches, found = matches[i+1:], true
			break
		}
		if !found {
			return metricDrilldownPage[V]{}, stale()
		}
	}
	if len(matches) > limit {
		matches = matches[:limit]
		last := matches[len(matches)-1]
		page.NextCursor, err = encodePanoramaCursor(panoramaViewCursor{
			Version: panoramaAnchorCursorVersion, Scope: scope, State: state, ProjectID: last.key.ProjectID,
			ID: last.id(), Anchor: anchor(last),
		})
		if err != nil {
			return metricDrilldownPage[V]{}, err
		}
	}
	targets := make([]workItemRevisionTarget, len(matches))
	for i, match := range matches {
		object, exists := byKey[match.key]
		if !exists {
			return metricDrilldownPage[V]{}, errors.New("unknown authorized panorama metric object")
		}
		targets[i] = plan.sources[object.SourceIndex].workItemRevisionTarget(object.RecordID)
	}
	revisions, err := loadWorkItemRevisionScope(ctx, tx, actor, targets, authzsql.Active)
	if err != nil {
		return metricDrilldownPage[V]{}, err
	}
	for i, match := range matches {
		revision := revisions[targets[i].workItemRevisionKey]
		if revision == "" {
			return metricDrilldownPage[V]{}, invisibleRecord()
		}
		item := plan.projectDrilldownObject(byKey[match.key], revision)
		if err := item.setContribution(match.contributions, formula); err != nil {
			return metricDrilldownPage[V]{}, err
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}

func (plan panoramaMetricPlan) selectDrilldownObjects(ctx context.Context, tx *sql.Tx, objects []panoramaMetricObjectRow, keys []*string,
	measures []PanoramaMetricMeasure, formula bool,
) ([]panoramaMetricObjectMatch, error) {
	if len(objects) == 0 {
		return nil, nil
	}
	relation, args, err := panoramaMetricObjectCandidates(objects, plan.columnIDs, plan.columns, plan.input.Filter, 0)
	if err != nil {
		return nil, err
	}
	query := &recordQueryStatement{args: args}
	columns, err := plan.drilldownContributionColumns(measures, query.bind)
	if err != nil {
		return nil, err
	}
	for i, dimension := range metricDimensions(plan.input) {
		expression, kind := panoramaMetricDimensionExpression(dimension, plan.columns)
		operand := "NULL"
		if keys[i] != nil {
			operand = (panoramaOperationColumn{kind: kind}).operand(query.bind, *keys[i])
		}
		relation += " AND " + expression + " IS NOT DISTINCT FROM " + operand
	}
	eligible, contribution := panoramaMetricDrilldownProjection(measures, formula, query.bind)
	statement := `WITH projected AS NOT MATERIALIZED (
		SELECT r.project_id,r.record_id,r.node_id,COALESCE(r.member_id,'') AS member_id,` + strings.Join(columns, ", ") + ` ` + relation + `
	) SELECT project_id,record_id,node_id,member_id,` + contribution + ` FROM projected WHERE ` + eligible + `
	ORDER BY project_id COLLATE "C",record_id,node_id COLLATE "C",member_id COLLATE "C"`
	return queryRows(ctx, tx, func(row scanner) (panoramaMetricObjectMatch, error) {
		var match panoramaMetricObjectMatch
		err := row.Scan(&match.key.ProjectID, &match.key.RecordID, &match.key.NodeID, &match.key.MemberID, &match.contributions)
		return match, err
	}, statement, query.args...)
}

func (match panoramaMetricObjectMatch) id() string {
	encoded, _ := json.Marshal(match.key)
	return recordQueryChecksum(encoded)
}

func (match panoramaMetricObjectMatch) anchor(object panoramaMetricObjectRow, input PanoramaMetricQueryInput) string {
	if input.DateRange == nil && !panoramaMetricUsesMemberSchedule(input.Object) {
		// Preserve existing cursors. Without a range the estimate already identifies the allocation.
		object.PlannedStartDate, object.PlannedDueDate, object.AllocatedMinutes = "", "", nil
	}
	parts := []any{object, match.contributions}
	if object.personalPlanScope != "" {
		parts = append(parts, object.personalPlanScope)
	}
	if panoramaMetricIsNodeWorkload(input.Object) && input.DateRange != nil {
		parts = append(parts, panoramaMetricWorkloadAnchorSchedules(object.personalWorkloadSchedules))
	}
	encoded, _ := json.Marshal(parts)
	return recordQueryChecksum(encoded)
}

func panoramaMetricWorkloadAnchorSchedules(schedules []Schedule) []Schedule {
	known := make([]Schedule, 0, len(schedules))
	for _, schedule := range schedules {
		if schedule.EstimateMinutes != nil {
			known = append(known, schedule)
		}
	}
	// Dates and known minutes determine allocation. A reordering of the same
	// components has no effect and must not change a cursor's anchor.
	slices.SortFunc(known, compareWorkloadSchedule)
	return known
}

func (plan panoramaMetricPlan) projectDrilldownObject(object panoramaMetricObjectRow, revision WorkItemRevision) PanoramaMetricDrilldownItem {
	source := plan.sources[object.SourceIndex]
	id := object.NodeID
	if plan.input.Object == panoramaMetricObjectSubtask || plan.input.Object == panoramaMetricObjectSubtaskContributor || panoramaMetricIsWorkItemWorkload(plan.input.Object) {
		id = object.RecordID
	}
	item := source.metricDrilldownViewItem()
	item.TypeName = object.RecordTypeName
	item.Record = WorkItemQuerySnapshot{Revision: revision,
		RecordQueryItem: RecordQueryItem{ID: object.RecordID, TypeID: object.RecordTypeID, Title: object.RecordTitle,
			Status: object.RecordStatus, CreatedAt: object.RecordCreatedAt,
			Values: map[string]json.RawMessage{}, AssigneeIDs: []string{}}}
	return PanoramaMetricDrilldownItem{
		PanoramaViewItem: item,
		Object: &PanoramaMetricObjectItem{Kind: plan.input.Object, ID: id, ParentRecordID: object.ParentRecordID,
			Name: object.Name, Status: object.Status, EstimatedMinutes: object.EstimateMinutes,
			PlannedStartDate: object.PlannedStartDate, PlannedDueDate: object.PlannedDueDate, AllocatedMinutes: object.AllocatedMinutes,
			ActualMinutes: object.ActualMinutes, MemberID: object.MemberID, EntryCount: object.EntryCount},
	}
}
