package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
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

func (plan panoramaMetricPlan) drilldownObjects(ctx context.Context, tx *sql.Tx, actor Principal, calendar TenantWorkCalendar, page PanoramaMetricDrilldownPage,
	keys []*string, measures []PanoramaMetricMeasure, formula bool, position panoramaViewCursor, limit int, scope, state string,
) (PanoramaMetricDrilldownPage, error) {
	objects, err := plan.loadAuthorizedObjects(ctx, tx, actor, calendar)
	if err != nil {
		return PanoramaMetricDrilldownPage{}, err
	}
	byKey := make(map[panoramaMetricObjectKey]panoramaMetricObjectRow, len(objects))
	for _, object := range objects {
		key := panoramaMetricObjectKey{ProjectID: object.ProjectID, RecordID: object.RecordID, NodeID: object.NodeID, MemberID: object.MemberID}
		byKey[key] = object
	}
	matches, err := plan.selectDrilldownObjects(ctx, tx, objects, keys, measures, formula)
	if err != nil {
		return PanoramaMetricDrilldownPage{}, err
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
			if match.anchor(byKey[match.key], plan.input) != position.Anchor {
				return PanoramaMetricDrilldownPage{}, stale()
			}
			matches, found = matches[i+1:], true
			break
		}
		if !found {
			return PanoramaMetricDrilldownPage{}, stale()
		}
	}
	if len(matches) > limit {
		matches = matches[:limit]
		last := matches[len(matches)-1]
		cursor := panoramaViewCursor{recordQueryPosition: recordQueryPosition{
			Version: 2, Scope: scope, ViewRevision: page.ViewRevision, ID: last.id(),
		}, ProjectID: last.key.ProjectID, State: state, Anchor: last.anchor(byKey[last.key], plan.input)}
		encoded, err := json.Marshal(cursor)
		if err != nil {
			return PanoramaMetricDrilldownPage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(encoded)
	}
	for _, match := range matches {
		object, exists := byKey[match.key]
		if !exists {
			return PanoramaMetricDrilldownPage{}, errors.New("unknown authorized panorama metric object")
		}
		item := plan.projectDrilldownObject(object)
		if err := item.setContribution(match.contributions, formula); err != nil {
			return PanoramaMetricDrilldownPage{}, err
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

func (plan panoramaMetricPlan) projectDrilldownObject(object panoramaMetricObjectRow) PanoramaMetricDrilldownItem {
	source := plan.sources[object.SourceIndex]
	id := object.NodeID
	if plan.input.Object == panoramaMetricObjectSubtask || plan.input.Object == panoramaMetricObjectSubtaskContributor || panoramaMetricIsWorkItemWorkload(plan.input.Object) {
		id = object.RecordID
	}
	return PanoramaMetricDrilldownItem{
		PanoramaViewItem: PanoramaViewItem{Project: source.project, SpaceName: source.spaceName, TypeName: object.RecordTypeName,
			Record: RecordQueryItem{ID: object.RecordID, TypeID: object.RecordTypeID, Title: object.RecordTitle,
				Status: object.RecordStatus, Revision: object.RecordRevision, CreatedAt: object.RecordCreatedAt,
				Values: map[string]json.RawMessage{}, AssigneeIDs: []string{}},
		},
		Object: &PanoramaMetricObjectItem{Kind: plan.input.Object, ID: id, ParentRecordID: object.ParentRecordID,
			Name: object.Name, Status: object.Status, EstimatedMinutes: object.EstimateMinutes,
			PlannedStartDate: object.PlannedStartDate, PlannedDueDate: object.PlannedDueDate, AllocatedMinutes: object.AllocatedMinutes,
			ActualMinutes: object.ActualMinutes, MemberID: object.MemberID, EntryCount: object.EntryCount},
	}
}
