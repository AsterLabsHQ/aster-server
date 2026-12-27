package views

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestPanoramaMetricTeamSelection(t *testing.T) {
	const first = "019abbbb-0000-7000-8000-00000000000a"
	const last = "019abbbb-0000-7000-8000-00000000000b"
	query := PanoramaMetricQueryInput{Measures: []PanoramaMetricMeasure{{ID: "people", Operation: "count"}}}
	for _, object := range []string{configengine.PanoramaMetricObjectNodeTeamWorkload, configengine.PanoramaMetricObjectWorkItemTeamWorkload} {
		query.Object, query.TeamIDs = object, []string{last, first}
		normalized, err := configengine.NormalizePanoramaMetricQuery(query)
		if err != nil || !slices.Equal(normalized.TeamIDs, []string{first, last}) || query.TeamIDs[0] != last {
			t.Fatalf("team selector did not normalize without mutating the input: %v, %v", normalized.TeamIDs, err)
		}

		unfiltered := normalized
		unfiltered.TeamIDs = nil
		encoded, err := encodeMetricChartQuery(unfiltered, nil)
		if err != nil || strings.Contains(string(encoded), "teamIds") {
			t.Fatalf("unfiltered chart changed its persisted query: %s, %v", encoded, err)
		}
	}
	for _, test := range []struct {
		object string
		ids    []string
	}{
		{configengine.PanoramaMetricObjectNodeTeamWorkload, []string{}},
		{configengine.PanoramaMetricObjectNodeTeamWorkload, []string{first, first}},
		{configengine.PanoramaMetricObjectNodeTeamWorkload, []string{strings.ToUpper(first)}},
		{configengine.PanoramaMetricObjectNodeTeamWorkload, []string{"00000000-0000-0000-0000-000000000000"}},
		{configengine.PanoramaMetricObjectNodeTeamWorkload, []string{"unqualified-team-id"}},
		{configengine.PanoramaMetricObjectNodeTeamWorkload, make([]string, configengine.MaxPanoramaMetricTeams+1)},
		{configengine.PanoramaMetricObjectWorkItemPersonalWorkload, []string{first}},
		{configengine.PanoramaMetricObjectNode, []string{first}},
	} {
		query.Object, query.TeamIDs = test.object, test.ids
		_, err := configengine.NormalizePanoramaMetricQuery(query)
		var problem *errs.Error
		if !errors.As(err, &problem) || problem.Code != "invalid_panorama_metric_query" {
			t.Fatalf("unexpected validation for %q / %v: %v", test.object, test.ids, err)
		}
	}
}
