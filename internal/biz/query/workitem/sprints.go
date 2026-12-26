package workitem

import (
	"time"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	SprintStatePlanned   = "planned"
	SprintStateActive    = "active"
	SprintStateCompleted = "completed"
)

// SprintScopeEntry separates live values from the estimates at entry and completion.
type SprintScopeEntry struct {
	Item                 SprintReportItem
	AddedAt              time.Time
	Initial              bool
	EntryEstimateMinutes *int
	FinalCategory        *string
	FinalEstimateMinutes *int
}

func sprintMinutes(estimate *int) int64 {
	if estimate == nil {
		return 0
	}
	return int64(*estimate)
}

func (report *SprintReport) AddPlannedItem(item SprintReportItem) {
	item.Scope = "initial"
	if item.StatusCategory != "terminated" {
		report.Committed.ItemCount++
		report.Committed.EstimateMinutes += sprintMinutes(item.EstimateMinutes)
	}
	report.addItem(item)
}

// AddRecordedItems uses the first and last stays of each item in record and sequence order.
func (report *SprintReport) AddRecordedItems(entries []SprintScopeEntry) {
	for i := 0; i < len(entries); {
		j := i + 1
		for j < len(entries) && entries[j].Item.ID == entries[i].Item.ID {
			j++
		}
		first, last := entries[i], entries[j-1]
		i = j

		// Older sprints can lack a start event. A visible stay proves they had started.
		if !first.AddedAt.IsZero() && (report.Sprint.StartedAt == nil || first.AddedAt.Before(*report.Sprint.StartedAt)) {
			at := first.AddedAt.UTC()
			report.Sprint.StartedAt = &at
		}
		item := last.Item
		var entryEstimate int64
		if first.Initial {
			item.Scope = "initial"
			entryEstimate = sprintMinutes(first.EntryEstimateMinutes)
			report.Committed.ItemCount++
			report.Committed.EstimateMinutes += entryEstimate
		} else {
			item.Scope = "added"
			entryEstimate = sprintMinutes(last.EntryEstimateMinutes)
			report.Added.ItemCount++
			report.Added.EstimateMinutes += entryEstimate
		}

		if item.RemovedAt != nil {
			item.Scope = "removed"
			item.EstimateMinutes = last.EntryEstimateMinutes
			report.Removed.ItemCount++
			report.Removed.EstimateMinutes += entryEstimate
		} else if report.Sprint.State == SprintStateCompleted && last.FinalCategory != nil {
			item.StatusCategory = *last.FinalCategory
			item.EstimateMinutes = last.FinalEstimateMinutes
		}
		report.addItem(item)
	}
}

func (report *SprintReport) addItem(item SprintReportItem) {
	item.Completed = item.RemovedAt == nil && item.StatusCategory == "done"
	if item.RemovedAt == nil && item.StatusCategory != "terminated" {
		minutes := sprintMinutes(item.EstimateMinutes)
		report.Sprint.ItemCount++
		report.Sprint.EstimateMinutes += minutes
		if item.Completed {
			report.Completed.ItemCount++
			report.Completed.EstimateMinutes += minutes
			report.Sprint.CompletedItemCount++
			report.Sprint.CompletedEstimateMinutes += minutes
		} else {
			report.Incomplete.ItemCount++
			report.Incomplete.EstimateMinutes += minutes
		}
	}
	// The detail limit must not truncate caller-visible totals.
	if len(report.Items) < workitemmodel.MaxSprintScopeItems {
		report.Items = append(report.Items, item)
	}
}
