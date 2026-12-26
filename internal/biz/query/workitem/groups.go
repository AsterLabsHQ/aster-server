package workitem

import viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"

const MaxRecordGroups = 1000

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
