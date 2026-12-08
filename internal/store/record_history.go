package store

import (
	"encoding/json"

	"ones.local/backend/internal/workitemkit"
)

type (
	RecordHistoryChange = workitemkit.RecordHistoryChange
	RecordHistoryActor  = workitemkit.RecordHistoryActor
	RecordHistoryEntry  = workitemkit.RecordHistoryEntry
	RecordHistoryPage   = workitemkit.RecordHistoryPage
)

func recordContentChanges(before, after Record, fieldIDs []string) []RecordHistoryChange {
	changes := make([]RecordHistoryChange, 0, len(fieldIDs)+1)
	if before.Title != after.Title {
		var previous json.RawMessage
		if before.ID != "" {
			previous, _ = json.Marshal(before.Title)
		}
		current, _ := json.Marshal(after.Title)
		changes = append(changes, RecordHistoryChange{Field: "title", Before: previous, After: current})
	}
	for _, id := range fieldIDs {
		changes = append(changes, RecordHistoryChange{Field: "value", FieldID: id, Before: before.Values[id], After: after.Values[id]})
	}
	return changes
}
