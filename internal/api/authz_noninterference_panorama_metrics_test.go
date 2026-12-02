package api_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld"
)

func TestAuthorizationPanoramaMetricsHiddenDonorNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	authzWorldResult(world.repo.SetProjectMember(world.ctx, world.admin, world.project.ID, world.editor.MemberID, "admin")).require(t)
	first := world.ticket("A visible metric row", "", "1", false)
	last := world.ticket("C visible metric row", "", "3", false)

	hiddenWorld := world
	hiddenSpace := authzWorldResult(world.repo.CreateSpace(world.ctx, world.admin, "Private metric donor")).require(t)
	hiddenWorld.project = authzWorldResult(createDefinedProject(world.ctx, world.repo, world.admin,
		store.CreateProjectInput{Name: "Private metric project", SpaceID: hiddenSpace.ID},
		workItemDeliveryDefinition("world", "Private metric item", "Private metric help"))).require(t)
	hidden := hiddenWorld.ticket("B private metric row", "", "2", false)
	world.http.expectProblem(http.MethodGet, "/open/v1/projects/"+hiddenWorld.project.ID+"/record-schema",
		world.reader, nil, http.StatusNotFound, "project_not_found")

	visibleDonor := store.PanoramaViewSource{ProjectID: world.project.ID, TypeID: "ticket-world"}
	hiddenDonor := store.PanoramaViewSource{ProjectID: hiddenWorld.project.ID, TypeID: "ticket-world"}
	view := authzWorldResult(world.repo.CreatePanoramaView(world.ctx, world.admin, store.PanoramaViewInput{
		Name: "Metric donor observation fixture", SpaceID: world.project.SpaceID, Visibility: "shared",
		Sort: "title_asc", Sources: []store.PanoramaViewSource{visibleDonor},
	})).require(t)
	path := "/open/v1/panorama-views/" + view.ID
	metric := store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}
	aggregateQuery := func(auth string) testworld.Query {
		return world.query(http.MethodPost, auth, "", func(string) (string, any) {
			return path + "/metrics:query", metric
		})
	}
	drilldownQuery := func(auth string) testworld.Query {
		return world.query(http.MethodPost, auth, "nextCursor", func(cursor string) (string, any) {
			return path + "/metrics:drilldown", store.PanoramaMetricDrilldownInput{
				Query: &metric, Keys: []*string{}, MeasureID: "count", ViewRevision: view.Revision,
				Limit: 1, Cursor: cursor,
			}
		})
	}
	checkAggregate := func(label, auth string, want int64) []testworld.Response {
		t.Helper()
		pages := captureAuthzWorld(t, label, aggregateQuery(auth), http.StatusOK, 1)
		var result store.PanoramaMetricResult
		if err := json.Unmarshal(pages[0].Body, &result); err != nil {
			t.Fatalf("%s: decode metric result: %v", label, err)
		}
		if result.ViewRevision != view.Revision || len(result.Buckets) != 1 || result.Buckets[0].RowCount != want {
			t.Fatalf("%s: want revision %d and one bucket of %d rows, got %s", label, view.Revision, want, pages[0].Body)
		}
		count := result.Buckets[0].Values["count"]
		if count == nil || *count != strconv.FormatInt(want, 10) {
			t.Fatalf("%s: want count %d, got %s", label, want, pages[0].Body)
		}
		return pages
	}
	checkDrilldown := func(label, auth string, want ...string) ([]testworld.Response, string) {
		t.Helper()
		pages := captureAuthzWorld(t, label, drilldownQuery(auth), http.StatusOK, len(want))
		var firstCursor string
		for i, page := range pages {
			var result store.PanoramaMetricDrilldownPage
			if err := json.Unmarshal(page.Body, &result); err != nil {
				t.Fatalf("%s page %d: decode drilldown: %v", label, i+1, err)
			}
			if result.ViewRevision != view.Revision || len(result.Items) != 1 || result.Items[0].Record.ID != want[i] {
				t.Fatalf("%s page %d: want revision %d and record %s, got %s", label, i+1, view.Revision, want[i], page.Body)
			}
			if (result.NextCursor != "") != (i+1 < len(want)) {
				t.Fatalf("%s page %d: invalid continuation: %s", label, i+1, page.Body)
			}
			if i == 0 {
				firstCursor = result.NextCursor
			}
		}
		return pages, firstCursor
	}

	before := checkAggregate("project admin before hidden donor", world.reader, 2)
	beforePages, priorCursor := checkDrilldown("project admin drilldown before hidden donor", world.reader, first.ID, last.ID)
	checkAggregate("owner before hidden donor", world.owner, 2)
	checkDrilldown("owner drilldown before hidden donor", world.owner, first.ID, last.ID)

	// Only the unreadable donor list entry differs between worlds. Publishing
	// via the API would also change the stored revision and invalidate cursors.
	sources := authzWorldResult(json.Marshal([]store.PanoramaViewSource{visibleDonor, hiddenDonor})).require(t)
	updated := authzWorldResult(world.db.ExecContext(world.ctx, `UPDATE panorama_views
		SET settings=jsonb_set(settings, '{sources}', $5::jsonb)
		WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4)`,
		world.admin.TenantID, view.SpaceID, view.ID, view.Revision, string(sources))).require(t)
	if count := authzWorldResult(updated.RowsAffected()).require(t); count != 1 {
		t.Fatalf("expected to change exactly one panorama donor list, updated %d rows", count)
	}

	checkAggregate("owner sees added donor", world.owner, 3)
	checkDrilldown("owner drilldown includes added donor", world.owner, first.ID, hidden.ID, last.ID)
	after := checkAggregate("project admin after hidden donor", world.reader, 2)
	afterPages, _ := checkDrilldown("project admin drilldown after hidden donor", world.reader, first.ID, last.ID)
	resumed := drilldownQuery(world.reader)
	resumed.InitialCursor = priorCursor
	continued := captureAuthzWorld(t, "project admin reuses prior cursor after hidden donor", resumed, http.StatusOK, 1)

	if err := testworld.Equal(before, after); err != nil {
		t.Errorf("added unreadable donor changed the aggregate response: %v", err)
	}
	if err := testworld.Equal(beforePages, afterPages); err != nil {
		t.Errorf("added unreadable donor changed drilldown responses: %v", err)
	}
	if err := testworld.Equal(beforePages[1:], continued); err != nil {
		t.Errorf("added unreadable donor changed prior cursor continuation: %v", err)
	}
}
