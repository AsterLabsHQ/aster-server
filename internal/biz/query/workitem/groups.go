package workitem

import viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"

const (
	MaxRecordGroups      = 1000
	MaxRecordQueryOffset = 1_000_000
	MaxRecordQueryFields = 84
	MaxGroupWindows      = 25
	MaxWindowCards       = 50
	MaxGroupCards        = 200
)

// ValidWindows budgets slots before deduplicating records shared by several lanes.
func (input RecordGroupInput) ValidWindows() bool {
	if input.Windows == nil {
		return input.FieldIDs == nil
	}
	if len(input.Windows) == 0 || len(input.Windows) > MaxGroupWindows ||
		input.GroupBy != (RecordGroupBy{Property: "status"}) || input.Search != "" {
		return false
	}
	if input.FieldIDs != nil {
		if len(*input.FieldIDs) > MaxRecordQueryFields {
			return false
		}
		for _, id := range *input.FieldIDs {
			if !ConfigIdentifier.MatchString(id) {
				return false
			}
		}
	}
	seen := make(map[[2]string]bool, len(input.Windows))
	total := 0
	for _, window := range input.Windows {
		if !ConfigIdentifier.MatchString(window.StatusID) || window.Offset < 0 || window.Offset > MaxRecordQueryOffset ||
			window.Limit < 1 || window.Limit > MaxWindowCards {
			return false
		}
		key := [2]string{window.StatusID, ""}
		if window.LaneKey != nil {
			if input.SwimlaneBy == nil || !ConfigIdentifier.MatchString(*window.LaneKey) {
				return false
			}
			key[1] = *window.LaneKey
		}
		total += window.Limit
		if seen[key] || total > MaxGroupCards {
			return false
		}
		seen[key] = true
	}
	return true
}

func (input RecordGroupInput) ValidSwimlane() bool {
	if input.SwimlaneBy == nil {
		return true
	}
	lane := viewsquery.BoardSwimlaneBy(*input.SwimlaneBy)
	return input.GroupBy == (RecordGroupBy{Property: "status"}) && lane.Valid() &&
		(lane.FieldID == "" || ConfigIdentifier.MatchString(lane.FieldID))
}

// Count limits before trimming columns. A card can appear in several cells.
func (result *RecordGroupResult) ApplyColumnLimits(limits []viewsquery.BoardColumnLimit) {
	counts := make(map[string]int64, len(result.Groups))
	for _, column := range result.Groups {
		if column.Key != nil {
			counts[*column.Key] = column.Count
		}
	}
	result.ColumnLimits = make([]RecordColumnLimit, len(limits))
	for i, limit := range limits {
		count := counts[limit.StatusID]
		result.ColumnLimits[i] = RecordColumnLimit{
			StatusID: limit.StatusID, Limit: limit.Limit, Count: count, OverLimit: count > int64(limit.Limit),
		}
	}
}

// The query returns one extra group on each axis and one extra cell to detect overflow.
func (result *RecordGroupResult) TrimGroups(limit int) {
	result.HasMore = len(result.Groups) > limit || len(result.Swimlanes) > limit || len(result.Cells) > limit
	result.Groups = result.Groups[:min(len(result.Groups), limit)]
	result.Swimlanes = result.Swimlanes[:min(len(result.Swimlanes), limit)]
	result.Cells = result.Cells[:min(len(result.Cells), limit)]
}
