package panorama

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPanoramaSettingsEditDistinguishesOmittedAndClearedSections(t *testing.T) {
	revision := strings.Repeat("a", 64)
	decode := func(payload string) PanoramaViewEditInput {
		t.Helper()
		var input PanoramaViewEditInput
		if err := json.Unmarshal([]byte(payload), &input); err != nil {
			t.Fatal(err)
		}
		normalized, err := normalizePanoramaViewEdit(input)
		if err != nil {
			t.Fatal(err)
		}
		return normalized
	}
	omitted := decode(`{"revision":"` + revision + `","name":" revised "}`)
	if omitted.Name == nil || *omitted.Name != "revised" || omitted.Sources != nil || omitted.Columns != nil ||
		omitted.DefaultOperations != nil || omitted.WorkloadTimelineDefaults != nil {
		t.Fatalf("omitted sections became mutations: %+v", omitted)
	}
	cleared := decode(`{"revision":"` + revision + `","sources":[],"columns":[],"defaultOperations":{},"workloadTimelineDefaults":{}}`)
	if cleared.Sources == nil || len(*cleared.Sources) != 0 || cleared.Columns == nil || len(*cleared.Columns) != 0 ||
		cleared.DefaultOperations == nil || cleared.DefaultOperations.Active() || cleared.WorkloadTimelineDefaults == nil {
		t.Fatalf("clear requests were lost: %+v", cleared)
	}
}
