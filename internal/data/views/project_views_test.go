package views

import (
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestFixedViewMembershipShape(t *testing.T) {
	const recordA = "018fa000-0000-7000-8000-000000000001"
	const recordZ = "018fa000-0000-7000-8000-000000000002"
	selection := []string{recordZ, recordA}
	seed, err := fixedViewSeed(ViewInput{Scope: viewScopeFixed, RecordIDs: &selection})
	if err != nil || !slices.Equal(seed, []string{recordA, recordZ}) || selection[0] != recordZ {
		t.Fatalf("seed normalization = %v, %v; input %v", seed, err, selection)
	}
	condition := ViewInput{Scope: "", RecordIDs: &selection}
	if _, err := fixedViewSeed(condition); !errs.HasCode(err, "invalid_fixed_view_membership") {
		t.Fatalf("condition accepted explicit membership: %v", err)
	}
	const revision = "5555555555555555555555555555555555555555555555555555555555555555"
	for _, input := range []FixedViewMembershipInput{
		{Revision: revision},
		{Revision: revision, AddRecordIDs: []string{recordA, recordA}},
		{Revision: revision, AddRecordIDs: []string{recordA}, RemoveRecordIDs: []string{recordA}},
		{Revision: revision, RemoveRecordIDs: []string{"not a system id"}},
	} {
		if _, err := normalizeFixedViewMembership(input); !errs.HasCode(err, "invalid_fixed_view_membership") {
			t.Fatalf("invalid membership change accepted: %+v, %v", input, err)
		}
	}
}

func TestValidateMetricChartRef(t *testing.T) {
	const chartID = "019951e3-2c18-7000-8000-000000000011"
	const boardID = "019951e3-2c18-7000-8000-000000000021"
	const recordID = "019951e3-2c18-7000-8000-000000000031"

	for _, valid := range []MetricChartRef{
		{Kind: metricChartPanoramaOwner, ChartID: chartID, ViewID: "portfolio"},
		{Kind: metricChartProjectOwner, ChartID: chartID, ProjectID: "delivery", ViewID: "release"},
		{Kind: metricChartBoardOwner, ChartID: chartID, BoardID: boardID},
		{Kind: metricChartDetailOwner, ChartID: chartID, ProjectID: "delivery", RecordID: recordID},
	} {
		if err := validateMetricChartRef(valid); err != nil {
			t.Errorf("valid ref %+v rejected: %v", valid, err)
		}
	}
	for _, bad := range []MetricChartRef{
		{Kind: metricChartPanoramaOwner, ChartID: "not-uuid", ViewID: "portfolio"},
		{Kind: metricChartPanoramaOwner, ChartID: chartID, ViewID: "portfolio", ProjectID: "extra"},
		{Kind: metricChartProjectOwner, ChartID: chartID, ViewID: "release"},
		{Kind: metricChartBoardOwner, ChartID: chartID, BoardID: "not-uuid"},
		{Kind: metricChartDetailOwner, ChartID: chartID, ProjectID: "delivery", RecordID: "legacy"},
		{Kind: "unknown", ChartID: chartID},
	} {
		if err := validateMetricChartRef(bad); !errs.HasCode(err, "invalid_metric_chart_ref") {
			t.Errorf("invalid ref %+v returned %v", bad, err)
		}
	}
}

func TestValidateMetricBoardScopeAndFilters(t *testing.T) {
	if err := validateMetricBoardScope(MetricBoardScope{SpaceID: "space-a"}); err != nil {
		t.Fatalf("space scope rejected: %v", err)
	}
	if err := validateMetricBoardScope(MetricBoardScope{ProjectID: "proj-a"}); err != nil {
		t.Fatalf("project scope rejected: %v", err)
	}
	for _, bad := range []MetricBoardScope{
		{},
		{SpaceID: "space-a", ProjectID: "proj-a"},
		{SpaceID: "bad id"},
		{ProjectID: "bad id"},
	} {
		if err := validateMetricBoardScope(bad); !errs.HasCode(err, "invalid_metric_board") {
			t.Fatalf("bad scope %+v returned %v", bad, err)
		}
	}

	from := time.Date(2026, 10, 1, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	before := time.Date(2026, 10, 2, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	got, err := normalizeMetricBoardFilters(MetricBoardFilters{
		CreatedFrom:       &from,
		CreatedBefore:     &before,
		AssigneeMemberIDs: []string{"member-b", "member-a"},
		WorkItemTypes: []MetricBoardTypeFilter{
			{ProjectID: "proj-b", TypeID: "task"},
			{ProjectID: "proj-a", TypeID: "issue"},
		},
	})
	if err != nil {
		t.Fatalf("valid board filters rejected: %v", err)
	}
	if !slices.Equal(got.AssigneeMemberIDs, []string{"member-a", "member-b"}) ||
		got.WorkItemTypes[0].ProjectID != "proj-a" ||
		got.CreatedFrom.Location() != time.UTC || got.CreatedBefore.Location() != time.UTC {
		t.Fatalf("board filters did not normalize deterministically: %+v", got)
	}
	if _, err := normalizeMetricBoardFilters(MetricBoardFilters{CreatedFrom: &before, CreatedBefore: &from}); !errs.HasCode(err, "invalid_metric_board_filters") {
		t.Fatalf("inverted date window returned %v", err)
	}
}
