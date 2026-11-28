package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestPanoramaMetricTeamSelection(t *testing.T) {
	const first = "019abbbb-0000-7000-8000-00000000000a"
	const last = "019abbbb-0000-7000-8000-00000000000b"
	query := PanoramaMetricQueryInput{Measures: []PanoramaMetricMeasure{{ID: "people", Operation: "count"}}}
	for _, object := range []string{panoramaMetricObjectNodeTeamWorkload, panoramaMetricObjectWorkItemTeamWorkload} {
		query.Object, query.TeamIDs = object, []string{last, first}
		normalized, err := normalizePanoramaMetricQuery(query)
		if err != nil || !slices.Equal(normalized.TeamIDs, []string{first, last}) || query.TeamIDs[0] != last {
			t.Fatalf("team selector did not normalize without mutating the input: %v, %v", normalized.TeamIDs, err)
		}

		unfiltered := normalized
		unfiltered.TeamIDs = nil
		legacy, err := encodePanoramaMetricChartQuery(unfiltered)
		if err != nil || strings.Contains(string(legacy), "teamIds") {
			t.Fatalf("unfiltered chart changed its persisted query: %s, %v", legacy, err)
		}
	}
	for _, test := range []struct {
		object string
		ids    []string
	}{
		{panoramaMetricObjectNodeTeamWorkload, []string{}},
		{panoramaMetricObjectNodeTeamWorkload, []string{first, first}},
		{panoramaMetricObjectNodeTeamWorkload, []string{strings.ToUpper(first)}},
		{panoramaMetricObjectNodeTeamWorkload, []string{"00000000-0000-0000-0000-000000000000"}},
		{panoramaMetricObjectNodeTeamWorkload, []string{"unqualified-team-id"}},
		{panoramaMetricObjectNodeTeamWorkload, make([]string, maxPanoramaMetricTeams+1)},
		{panoramaMetricObjectWorkItemPersonalWorkload, []string{first}},
		{panoramaMetricObjectNode, []string{first}},
	} {
		query.Object, query.TeamIDs = test.object, test.ids
		_, err := normalizePanoramaMetricQuery(query)
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "invalid_panorama_metric_query" {
			t.Fatalf("unexpected validation for %q / %v: %v", test.object, test.ids, err)
		}
	}
}

func TestPanoramaMetricTeamSelectionIsProjectScoped(t *testing.T) {
	var unfiltered panoramaWorkloadTeamScope
	if !unfiltered.forProject("project").includes("member") {
		t.Fatal("omitted selector must retain all otherwise allowed members")
	}
	scoped := panoramaWorkloadTeamScope{"one": {"member": true}}
	if !scoped.forProject("one").includes("member") || scoped.forProject("two").includes("member") {
		t.Fatal("selected member eligibility must not follow a member into another project")
	}
}
