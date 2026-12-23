package workitem

import (
	"slices"
	"testing"
)

func TestRecordChangeEventNamesItsItems(t *testing.T) {
	const a, b, c = "0190a5b0-7e1c-7c55-8b43-0f6a3c1d2e4a", "0190a5b0-7e1c-7c55-8b43-0f6a3c1d2e4b", "0190a5b0-7e1c-7c55-8b43-0f6a3c1d2e4c"
	for name, test := range map[string]struct {
		event recordChangeEvent
		want  []string
	}{
		"item":           {recordChangeEvent{resourceType: "work_item", resourceID: a, details: []byte(`{"parentId":"` + b + `"}`)}, []string{a}},
		"plan":           {recordChangeEvent{resourceType: "work_item_plan", resourceID: a}, []string{a}},
		"comment":        {recordChangeEvent{resourceType: "record_comment", resourceID: b, details: []byte(`{"recordId":"` + a + `"}`)}, []string{a}},
		"link":           {recordChangeEvent{resourceType: "record_link", resourceID: c, details: []byte(`{"relationId":"r","sourceId":"` + a + `","targetId":"` + b + `"}`)}, []string{a, b}},
		"space link":     {recordChangeEvent{resourceType: "cross_space_link", details: []byte(`{"sourceRecordId":"` + a + `","targetRecordId":"` + b + `"}`)}, []string{a, b}},
		"task node":      {recordChangeEvent{resourceType: "work_item_node_task", resourceID: b, details: []byte(`{"ownerId":"` + a + `"}`)}, []string{a}},
		"work time":      {recordChangeEvent{resourceType: "work_time_entry", resourceID: b, details: []byte(`{"workItemId":"` + a + `"}`)}, []string{a}},
		"template":       {recordChangeEvent{resourceType: "task_template_application", details: []byte(`{"parentId":"` + a + `","taskIds":["` + b + `","` + c + `"]}`)}, []string{b, c, a}},
		"import":         {recordChangeEvent{resourceType: "record_import", resourceID: a, details: []byte(`{"importId":"` + a + `"}`)}, nil},
		"configuration":  {recordChangeEvent{resourceType: "project_config", resourceID: "project", details: []byte(`{}`)}, nil},
		"unexpected ids": {recordChangeEvent{resourceType: "record_comment", details: []byte(`{"recordId":"record"}`)}, []string{}},
	} {
		got, err := test.event.recordIDs()
		if err != nil || !slices.Equal(got, test.want) {
			t.Errorf("%s: got %v, %v, want %v", name, got, err, test.want)
		}
	}
	if _, err := (recordChangeEvent{resourceType: "record_link", details: []byte(`[]`)}).recordIDs(); err == nil {
		t.Error("malformed details are accepted")
	}
}
