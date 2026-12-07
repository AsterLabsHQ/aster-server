package store

import "encoding/json"

func projectPinnedCompoundValue(pinned, current Field, value json.RawMessage) json.RawMessage {
	if pinned.Kind != compoundFieldKind || current.Kind != compoundFieldKind {
		return value
	}
	rows, err := parseCompoundFieldRows(value)
	if err != nil {
		return value
	}
	children := indexBy(pinned.Children, func(child CompoundFieldChild) string { return child.ID })
	changed := false
	projectedRows := rows[:0]
	for _, row := range rows {
		for _, child := range current.Children {
			if cell, present := row[child.ID]; present && !pinnedCompoundCellFits(children[child.ID], child, cell) {
				delete(row, child.ID)
				changed = true
			}
		}
		if len(row) > 0 {
			projectedRows = append(projectedRows, row)
		}
	}
	if !changed {
		return value
	}
	// The decoder supplies valid JSON RawMessages, which keep numeric values exact.
	projected, _ := json.Marshal(projectedRows)
	return projected
}

func pinnedCompoundWriteWouldReplaceCurrentData(pinned, current Field, before, submitted json.RawMessage) bool {
	if pinned.Kind != compoundFieldKind || current.Kind != compoundFieldKind {
		return false
	}
	pinnedChildren := indexBy(pinned.Children, func(child CompoundFieldChild) string { return child.ID })
	currentChildren := indexBy(current.Children, func(child CompoundFieldChild) string { return child.ID })
	beforeRows, _ := parseCompoundFieldRows(before)
	for _, row := range beforeRows {
		for id, cell := range row {
			if !pinnedCompoundCellFits(pinnedChildren[id], currentChildren[id], cell) {
				return true
			}
		}
	}
	submittedRows, _ := parseCompoundFieldRows(submitted)
	for _, row := range submittedRows {
		for id := range row {
			if currentChildren[id].Kind != pinnedChildren[id].Kind {
				return true
			}
		}
	}
	return false
}

func pinnedCompoundCellFits(pinned, current CompoundFieldChild, value json.RawMessage) bool {
	return pinned.Kind == current.Kind && pinned.Kind != "" && validateSnapshotFieldValue(pinned.AsField(), value) == nil
}
