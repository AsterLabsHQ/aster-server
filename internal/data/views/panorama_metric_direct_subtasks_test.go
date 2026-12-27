package views

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestPanoramaMetricDirectSubtasksValidation(t *testing.T) {
	for _, object := range []string{configengine.PanoramaMetricObjectWorkItemPersonalWorkload, configengine.PanoramaMetricObjectWorkItemTeamWorkload,
		"", "work_item", configengine.PanoramaMetricObjectNode, configengine.PanoramaMetricObjectSubtask, configengine.PanoramaMetricObjectNodePersonalPlan,
		configengine.PanoramaMetricObjectNodePersonalWorkload, configengine.PanoramaMetricObjectNodeTeamWorkload,
		configengine.PanoramaMetricObjectNodeContributor, configengine.PanoramaMetricObjectSubtaskContributor} {
		t.Run(object, func(t *testing.T) {
			query := PanoramaMetricQueryInput{Object: object,
				Measures: []PanoramaMetricMeasure{{ID: "items", Operation: "count"}}}
			if _, err := configengine.NormalizePanoramaMetricQuery(query); err != nil {
				t.Fatalf("omitted option changed query validation: %v", err)
			}
			query.IncludeDirectSubtasks = true
			result, err := configengine.NormalizePanoramaMetricQuery(query)
			if object == configengine.PanoramaMetricObjectWorkItemPersonalWorkload || object == configengine.PanoramaMetricObjectWorkItemTeamWorkload {
				if err != nil || !result.IncludeDirectSubtasks {
					t.Fatalf("allowed option did not survive normalization: %#v, %v", result, err)
				}
				return
			}
			var problem *errs.Error
			if !errors.As(err, &problem) || problem.Code != "invalid_panorama_metric_query" {
				t.Fatalf("expected unsupported direct subtasks to return invalid_panorama_metric_query, got %v", err)
			}
		})
	}
}

func TestPanoramaMetricDirectSubtasksSavedQueryEncoding(t *testing.T) {
	omitted := []byte(`{"object":"work_item_team_workload","measures":[{"id":"workload","operation":"sum","columnId":"allocatedMinutes"}]}`)
	disabled := []byte(`{"object":"work_item_team_workload","includeDirectSubtasks":false,"measures":[{"id":"workload","operation":"sum","columnId":"allocatedMinutes"}]}`)
	enabled := []byte(`{"object":"work_item_team_workload","includeDirectSubtasks":true,"measures":[{"id":"workload","operation":"sum","columnId":"allocatedMinutes"}]}`)
	for _, test := range []struct {
		input, expected []byte
		includes        bool
	}{{omitted, omitted, false}, {disabled, omitted, false}, {enabled, enabled, true}} {
		var stored PanoramaMetricQueryInput
		if err := json.Unmarshal(test.input, &stored); err != nil {
			t.Fatal(err)
		}
		query, err := configengine.NormalizePanoramaMetricQuery(stored)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := encodeMetricChartQuery(query, nil)
		if err != nil || !bytes.Equal(encoded, test.expected) || query.IncludeDirectSubtasks != test.includes {
			t.Fatalf("chart query encoded as %s, want %s, error %v", encoded, test.expected, err)
		}
	}
}
