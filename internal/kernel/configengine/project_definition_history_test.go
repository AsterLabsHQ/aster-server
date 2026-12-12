package configengine

import (
	"encoding/json"
	"testing"
)

func TestCompareProjectDefinitionHistoryValuesFollowDirection(t *testing.T) {
	previous := ProjectDefinition{
		Revision:      1,
		Fields:        []ProjectField{{ID: "check", Name: "Old check", Kind: "text"}},
		NodeResources: []ProjectNodeResource{{ID: "check", Name: "Review"}},
	}
	next := ProjectDefinition{
		Revision:      2,
		Fields:        []ProjectField{{ID: "check", Name: "New check", Kind: "text"}},
		TaskResources: []ProjectTaskResource{{ID: "check", Name: "New task", TypeID: "task"}},
	}
	changes, err := compareProjectDefinitionHistory(previous, next)
	if err != nil || len(changes) != 3 {
		t.Fatalf("expected field, node and task changes, got %+v, %v", changes, err)
	}
	field, node, task := changes[0], changes[1], changes[2]
	if field.Kind != "field" || field.Action != "updated" || field.Name != "New check" ||
		node.Kind != "node_resource" || node.Action != "removed" || len(node.Before) == 0 || len(node.After) != 0 ||
		task.Kind != "task_resource" || task.Action != "added" || len(task.Before) != 0 || len(task.After) == 0 {
		t.Fatalf("unexpected ordered comparison: %+v", changes)
	}
	var before, after ProjectField
	if err := json.Unmarshal(field.Before, &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(field.After, &after); err != nil {
		t.Fatal(err)
	}
	if before.Name != "Old check" || after.Name != "New check" {
		t.Fatalf("wrong historical values: before=%+v after=%+v", before, after)
	}
	reversed, err := compareProjectDefinitionHistory(next, previous)
	if err != nil || len(reversed) != 3 || reversed[0].Name != "Old check" ||
		reversed[1].Action != "added" || reversed[2].Action != "removed" {
		t.Fatalf("wrong reversed comparison: %+v, %v", reversed, err)
	}
}
