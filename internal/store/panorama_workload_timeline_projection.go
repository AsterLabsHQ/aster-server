package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"slices"
	"time"
)

const (
	maxPanoramaWorkloadTimelineSegments = 20000
	timelineScheduled                   = "scheduled"
	timelineIncomplete                  = "incomplete"
	timelineUnscheduled                 = "unscheduled"
)

type PanoramaWorkloadTimelineInput struct {
	Scope                 string                               `json:"scope,omitempty"`
	DateRange             PanoramaMetricDateRange              `json:"dateRange"`
	TeamIDs               []string                             `json:"teamIds,omitempty"`
	MemberIDs             []string                             `json:"memberIds,omitempty"`
	Search                string                               `json:"search,omitempty"`
	IncludeDirectSubtasks bool                                 `json:"includeDirectSubtasks,omitempty"`
	IncludeUnscheduled    bool                                 `json:"includeUnscheduled,omitempty"`
	IncludeNodeTasks      bool                                 `json:"includeNodeTasks,omitempty"`
	OnlyScheduledMembers  bool                                 `json:"onlyScheduledMembers,omitempty"`
	NodeFilters           []PanoramaWorkloadTimelineNodeFilter `json:"nodeFilters,omitempty"`
	MemberSort            string                               `json:"memberSort,omitempty"`
	UseViewDefaults       bool                                 `json:"useViewDefaults,omitempty"`
	Limit                 int                                  `json:"limit,omitempty"`
	Cursor                string                               `json:"cursor,omitempty"`
}

type PanoramaWorkloadTimelinePage struct {
	ViewRevision     int64                            `json:"viewRevision"`
	CalendarRevision int64                            `json:"calendarRevision"`
	DateRange        PanoramaMetricDateRange          `json:"dateRange"`
	Days             []WorkCalendarDay                `json:"days"`
	Members          []PanoramaWorkloadTimelineMember `json:"members"`
	Items            []PanoramaWorkloadTimelineItem   `json:"items"`
	NextCursor       string                           `json:"nextCursor,omitempty"`
}

type PanoramaWorkloadTimelineMember struct {
	MemberID               string  `json:"memberId"`
	Name                   string  `json:"name"`
	ScheduledCount         int     `json:"scheduledCount"`
	ScheduledWorkItemCount int     `json:"scheduledWorkItemCount"`
	IncompleteCount        int     `json:"incompleteCount"`
	UnscheduledCount       int     `json:"unscheduledCount"`
	AllocatedMinutes       *string `json:"allocatedMinutes,omitempty"`
}

type PanoramaWorkloadTimelineItem struct {
	MemberID         string                             `json:"memberId"`
	ProjectID        string                             `json:"projectId"`
	ProjectName      string                             `json:"projectName"`
	RecordID         string                             `json:"recordId"`
	ParentRecordID   string                             `json:"parentRecordId"`
	RecordTitle      string                             `json:"recordTitle"`
	RecordTypeID     string                             `json:"recordTypeId"`
	Kind             string                             `json:"kind"`
	NodeID           string                             `json:"nodeId,omitempty"`
	Name             string                             `json:"name"`
	Status           string                             `json:"status"`
	PlannedStartDate string                             `json:"plannedStartDate,omitempty"`
	PlannedDueDate   string                             `json:"plannedDueDate,omitempty"`
	EstimatedMinutes *int                               `json:"estimatedMinutes,omitempty"`
	AllocatedMinutes *string                            `json:"allocatedMinutes,omitempty"`
	ScheduleStatus   string                             `json:"scheduleStatus"`
	Segments         []PanoramaWorkloadTimelineSegment  `json:"segments"`
	NodeTasks        []PanoramaWorkloadTimelineNodeTask `json:"nodeTasks,omitempty"`
}

type PanoramaWorkloadTimelineNodeTask struct {
	RecordID               string  `json:"recordId"`
	RecordTypeID           string  `json:"recordTypeId"`
	Title                  string  `json:"title"`
	Status                 string  `json:"status"`
	Revision               int64   `json:"revision"`
	ScheduleStatus         string  `json:"scheduleStatus"`
	PlannedStartDate       string  `json:"plannedStartDate,omitempty"`
	PlannedDueDate         string  `json:"plannedDueDate,omitempty"`
	DisplayStartDate       string  `json:"displayStartDate,omitempty"`
	DisplayDueDate         string  `json:"displayDueDate,omitempty"`
	TaskEstimatedMinutes   *int    `json:"taskEstimatedMinutes,omitempty"`
	MemberEstimatedMinutes *int    `json:"memberEstimatedMinutes,omitempty"`
	AllocatedMinutes       *string `json:"allocatedMinutes,omitempty"`
}

type PanoramaWorkloadTimelineSegment struct {
	StartDate        string `json:"startDate,omitempty"`
	DueDate          string `json:"dueDate,omitempty"`
	DisplayStartDate string `json:"displayStartDate,omitempty"`
	DisplayDueDate   string `json:"displayDueDate,omitempty"`
	EstimatedMinutes *int   `json:"estimatedMinutes,omitempty"`
}

type panoramaWorkloadTimelineRow struct {
	panoramaMetricObjectRow
	kind string
}

type panoramaWorkloadTimelineItem struct {
	PanoramaWorkloadTimelineItem
	firstDisplayDate string
}

func renderPanoramaWorkloadTimeline(ctx context.Context, input PanoramaWorkloadTimelineInput, view PanoramaView,
	sources []panoramaQuerySource, rows []panoramaWorkloadTimelineRow, memberLabels map[string]string,
	calendar TenantWorkCalendar, scope, state string,
) (PanoramaWorkloadTimelinePage, error) {
	position, err := decodePanoramaWorkloadTimelineCursor(input.Cursor, scope)
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	items := make([]panoramaWorkloadTimelineItem, 0, len(rows))
	remaining := maxPanoramaWorkloadTimelineSegments
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return PanoramaWorkloadTimelinePage{}, err
		}
		var segments []PanoramaWorkloadTimelineSegment
		var scheduled bool
		if row.workloadUnscheduled {
			if !input.IncludeUnscheduled {
				continue
			}
			segments = []PanoramaWorkloadTimelineSegment{}
		} else {
			segments, scheduled, err = panoramaWorkloadTimelineSegments(ctx, input, row, remaining)
			if err != nil {
				return PanoramaWorkloadTimelinePage{}, err
			}
			if len(segments) == 0 {
				continue
			}
		}
		if row.SourceIndex < 0 || row.SourceIndex >= len(sources) {
			return PanoramaWorkloadTimelinePage{}, errors.New("unknown source for authorized workload timeline row")
		}
		remaining -= len(segments)
		item := PanoramaWorkloadTimelineItem{
			MemberID: row.MemberID, ProjectID: row.ProjectID, ProjectName: sources[row.SourceIndex].project.Name,
			RecordID: row.RecordID, ParentRecordID: row.ParentRecordID, RecordTitle: row.RecordTitle, RecordTypeID: row.RecordTypeID,
			Kind: row.kind, NodeID: row.NodeID, Name: row.Name, Status: row.Status,
			ScheduleStatus: timelineUnscheduled, Segments: segments,
		}
		if !row.workloadUnscheduled {
			item.ScheduleStatus = timelineIncomplete
			item.PlannedStartDate, item.PlannedDueDate, item.EstimatedMinutes = row.PlannedStartDate, row.PlannedDueDate, row.EstimateMinutes
			if scheduled {
				item.ScheduleStatus = timelineScheduled
				item.AllocatedMinutes = row.AllocatedMinutes
			}
		}
		firstDate := ""
		for _, segment := range segments {
			if segment.DisplayStartDate != "" && (firstDate == "" || segment.DisplayStartDate < firstDate) {
				firstDate = segment.DisplayStartDate
			}
		}
		items = append(items, panoramaWorkloadTimelineItem{PanoramaWorkloadTimelineItem: item, firstDisplayDate: firstDate})
	}
	if input.OnlyScheduledMembers {
		scheduledMembers := make(map[string]bool)
		for _, item := range items {
			if item.ScheduleStatus == timelineScheduled {
				scheduledMembers[item.MemberID] = true
			}
		}
		items = slices.DeleteFunc(items, func(item panoramaWorkloadTimelineItem) bool {
			return !scheduledMembers[item.MemberID]
		})
	}
	summaries, err := summarizePanoramaWorkloadTimelineMembers(items, memberLabels)
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	slices.SortFunc(items, func(a, b panoramaWorkloadTimelineItem) int {
		if input.MemberSort != "" && a.MemberID != b.MemberID {
			if order := comparePanoramaWorkloadTimelineMembers(summaries[a.MemberID], summaries[b.MemberID], input.MemberSort); order != 0 {
				return order
			}
		}
		return comparePanoramaWorkloadTimelineItem(a, b)
	})
	if input.IncludeNodeTasks {
		if err := loadPanoramaWorkloadTimelineNodeTasks(ctx, sources, items, input, calendar); err != nil {
			return PanoramaWorkloadTimelinePage{}, err
		}
	}
	visibleLabels := make(map[string]string)
	for _, item := range items {
		visibleLabels[item.MemberID] = memberLabels[item.MemberID]
	}

	stateJSON, err := json.Marshal(struct {
		ViewRevision, CalendarRevision int64
		Authorization                  string
		Items                          []panoramaWorkloadTimelineItem
		MemberLabels                   map[string]string
	}{view.Revision, calendar.Revision, state, items, visibleLabels})
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	fingerprint := recordQueryChecksum(stateJSON)
	if input.Cursor != "" {
		if position.State != fingerprint {
			return PanoramaWorkloadTimelinePage{}, stalePanoramaWorkloadTimelineCursor()
		}
		if position.Offset >= len(items) {
			return PanoramaWorkloadTimelinePage{}, invalidPanoramaWorkloadTimelineCursor()
		}
	}
	end := min(position.Offset+input.Limit, len(items))
	page := PanoramaWorkloadTimelinePage{ViewRevision: view.Revision, CalendarRevision: calendar.Revision, DateRange: input.DateRange,
		Days: panoramaWorkloadTimelineDays(input.DateRange, calendar), Items: make([]PanoramaWorkloadTimelineItem, 0, end-position.Offset),
		Members: []PanoramaWorkloadTimelineMember{}}
	lastMemberID := ""
	for _, item := range items[position.Offset:end] {
		page.Items = append(page.Items, item.PanoramaWorkloadTimelineItem)
		if len(page.Members) == 0 || item.MemberID != lastMemberID {
			page.Members = append(page.Members, summaries[item.MemberID].member)
			lastMemberID = item.MemberID
		}
	}
	if end < len(items) {
		page.NextCursor, err = encodePanoramaWorkloadTimelineCursor(scope, fingerprint, end)
		if err != nil {
			return PanoramaWorkloadTimelinePage{}, err
		}
	}
	return page, nil
}

func panoramaWorkloadTimelineDays(window PanoramaMetricDateRange, calendar TenantWorkCalendar) []WorkCalendarDay {
	start, end, count, err := workCalendarPreviewRange(window.StartDate, window.EndDate)
	if err != nil {
		return []WorkCalendarDay{}
	}
	days := make([]WorkCalendarDay, 0, count)
	evaluate := newWorkCalendarEvaluator(calendar)
	for day := start; !day.After(end); day = day.AddDate(0, 0, 1) {
		days = append(days, WorkCalendarDay{Date: day.Format(time.DateOnly), Working: evaluate.isWorking(day)})
	}
	return days
}

func comparePanoramaWorkloadTimelineItem(a, b panoramaWorkloadTimelineItem) int {
	if primary := cmp.Or(cmp.Compare(a.MemberID, b.MemberID),
		cmp.Compare(panoramaWorkloadTimelineStatusRank(a.ScheduleStatus), panoramaWorkloadTimelineStatusRank(b.ScheduleStatus))); primary != 0 {
		return primary
	}
	if a.firstDisplayDate == "" && b.firstDisplayDate != "" {
		return 1
	}
	if a.firstDisplayDate != "" && b.firstDisplayDate == "" {
		return -1
	}
	return cmp.Or(cmp.Compare(a.firstDisplayDate, b.firstDisplayDate), cmp.Compare(a.ProjectID, b.ProjectID),
		cmp.Compare(a.RecordID, b.RecordID), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.NodeID, b.NodeID))
}

func panoramaWorkloadTimelineStatusRank(status string) int {
	switch status {
	case timelineScheduled:
		return 0
	case timelineIncomplete:
		return 1
	default:
		return 2
	}
}

type panoramaWorkloadTimelineMemberSummary struct {
	member           PanoramaWorkloadTimelineMember
	total            *big.Rat
	scheduledRecords map[[2]string]struct{}
}

func comparePanoramaWorkloadTimelineMembers(a, b *panoramaWorkloadTimelineMemberSummary, order string) int {
	switch order {
	case "scheduled_work_items_asc":
		return cmp.Compare(a.member.ScheduledWorkItemCount, b.member.ScheduledWorkItemCount)
	case "scheduled_work_items_desc":
		return cmp.Compare(b.member.ScheduledWorkItemCount, a.member.ScheduledWorkItemCount)
	}
	if a.total == nil || b.total == nil {
		switch {
		case a.total == nil && b.total == nil:
			return 0
		case a.total == nil:
			return 1
		default:
			return -1
		}
	}
	if order == "allocated_minutes_desc" {
		return b.total.Cmp(a.total)
	}
	return a.total.Cmp(b.total)
}

func summarizePanoramaWorkloadTimelineMembers(items []panoramaWorkloadTimelineItem,
	labels map[string]string,
) (map[string]*panoramaWorkloadTimelineMemberSummary, error) {
	byID := make(map[string]*panoramaWorkloadTimelineMemberSummary)
	for _, item := range items {
		summary := byID[item.MemberID]
		if summary == nil {
			summary = &panoramaWorkloadTimelineMemberSummary{member: PanoramaWorkloadTimelineMember{
				MemberID: item.MemberID, Name: labels[item.MemberID],
			}, scheduledRecords: make(map[[2]string]struct{})}
			byID[item.MemberID] = summary
		}
		switch item.ScheduleStatus {
		case timelineUnscheduled:
			summary.member.UnscheduledCount++
			continue
		case timelineIncomplete:
			summary.member.IncompleteCount++
			continue
		}
		summary.member.ScheduledCount++
		summary.scheduledRecords[[2]string{item.ProjectID, item.RecordID}] = struct{}{}
		if item.AllocatedMinutes != nil {
			minutes, valid := new(big.Rat).SetString(*item.AllocatedMinutes)
			if !valid {
				return nil, errors.New("invalid authorized workload allocation")
			}
			if summary.total == nil {
				summary.total = minutes
			} else {
				summary.total.Add(summary.total, minutes)
			}
		}
	}
	for _, summary := range byID {
		summary.member.ScheduledWorkItemCount = len(summary.scheduledRecords)
		if summary.total != nil {
			value, err := formatPanoramaMetricFormulaValue(summary.total)
			if err != nil {
				return nil, err
			}
			summary.member.AllocatedMinutes = &value
		}
	}
	return byID, nil
}

func panoramaWorkloadTimelineSegments(ctx context.Context, input PanoramaWorkloadTimelineInput, row panoramaWorkloadTimelineRow,
	remaining int,
) ([]PanoramaWorkloadTimelineSegment, bool, error) {
	if row.AllocatedMinutes == nil && !input.IncludeUnscheduled {
		return nil, false, nil
	}
	components := row.personalWorkloadSchedules
	if components == nil {
		components = []Schedule{{StartDate: row.PlannedStartDate, DueDate: row.PlannedDueDate, EstimateMinutes: row.EstimateMinutes}}
	}
	byDates := make(map[workloadScheduleDates]*int)
	ready := false
	for i, component := range components {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if i == len(components)-1 && row.personalWorkloadHasResidual {
			if row.personalWorkloadResidualSynthetic || (i > 0 && component.EstimateMinutes != nil && *component.EstimateMinutes == 0 &&
				row.EstimateMinutes != nil && *row.EstimateMinutes > 0) {
				continue
			}
		}
		start, due := component.StartDate, component.DueDate
		if panoramaWorkloadTimelineComponentOutsideWindow(component, input.DateRange) ||
			(start == "" && due == "" && component.EstimateMinutes == nil) {
			continue
		}
		datesComplete := start != "" && due != "" && start <= due
		componentReady := datesComplete && component.EstimateMinutes != nil
		if !componentReady && !input.IncludeUnscheduled {
			continue
		}
		ready = ready || componentReady
		key := workloadScheduleDates{start: start, due: due}
		total, exists := byDates[key]
		if !exists && len(byDates) >= remaining {
			return nil, false, panoramaWorkloadTimelineSegmentLimit()
		}
		if component.EstimateMinutes == nil {
			if !exists {
				byDates[key] = nil
			}
			continue
		}
		minutes := *component.EstimateMinutes
		if total != nil {
			if minutes > math.MaxInt-*total {
				return nil, false, panoramaWorkloadTimelineSegmentLimit()
			}
			minutes += *total
		}
		byDates[key] = &minutes
	}
	if len(byDates) == 0 || (!input.IncludeUnscheduled && !ready) {
		return nil, false, nil
	}
	segments := make([]PanoramaWorkloadTimelineSegment, 0, len(byDates))
	for dates, minutes := range byDates {
		segment := PanoramaWorkloadTimelineSegment{StartDate: dates.start, DueDate: dates.due, EstimatedMinutes: minutes}
		if dates.start != "" && dates.due != "" && dates.start <= dates.due {
			segment.DisplayStartDate, segment.DisplayDueDate = max(dates.start, input.DateRange.StartDate), min(dates.due, input.DateRange.EndDate)
		}
		segments = append(segments, segment)
	}
	slices.SortFunc(segments, func(a, b PanoramaWorkloadTimelineSegment) int {
		return cmp.Or(cmp.Compare(a.StartDate, b.StartDate), cmp.Compare(a.DueDate, b.DueDate))
	})
	return segments, ready && row.AllocatedMinutes != nil, nil
}

func panoramaWorkloadTimelineComponentOutsideWindow(component Schedule, window PanoramaMetricDateRange) bool {
	return (component.StartDate != "" && component.StartDate > window.EndDate) ||
		(component.DueDate != "" && component.DueDate < window.StartDate)
}

func panoramaWorkloadTimelineSegmentLimit() error {
	return invalid("panorama_workload_timeline_limit", "时间线包含的排期片段超出上限，请缩小查询范围")
}
