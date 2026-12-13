package server_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	querymetrics "github.com/AsterLabsHQ/aster-server/internal/data/query/metrics"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationPanoramaMetricsHiddenDonorNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	authzWorldResult(newDefinitionTestService(world.db, world.identity).SetProjectMember(world.ctx, definitionActorForAPITest(t, world.admin), world.project.ID, world.editor.MemberID, "admin")).require(t)
	first := world.ticket("A visible metric row", "", "1", false)
	last := world.ticket("C visible metric row", "", "3", false)

	hiddenWorld := world
	hiddenSpace := authzWorldResult(newDefinitionTestService(world.db, world.identity).CreateSpace(world.ctx, definitionActorForAPITest(t, world.admin), "Private metric donor")).require(t)
	hiddenWorld.project = authzWorldResult(createDefinedProject(world.ctx, world.definitions, world.adminActor,
		configmodel.CreateProjectInput{Name: "Private metric project", SpaceID: hiddenSpace.ID},
		workItemDeliveryDefinition("world", "Private metric item", "Private metric help"))).require(t)
	hidden := hiddenWorld.ticket("B private metric row", "", "2", false)
	world.http.expectProblem(http.MethodGet, "/open/v1/projects/"+hiddenWorld.project.ID+"/record-schema",
		world.reader, nil, http.StatusNotFound, "project_not_found")

	visibleDonor := viewsmodel.PanoramaViewSource{ProjectID: world.project.ID, TypeID: "ticket-world"}
	hiddenDonor := viewsmodel.PanoramaViewSource{ProjectID: hiddenWorld.project.ID, TypeID: "ticket-world"}
	view := authzWorldResult(newViewsTestService(world.db).CreatePanoramaView(world.ctx, viewsActorForAPITest(t, world.admin), viewsmodel.PanoramaViewInput{
		Name: "Metric donor observation fixture", SpaceID: world.project.SpaceID, Visibility: "shared",
		Sort: "title_asc", Sources: []viewsmodel.PanoramaViewSource{visibleDonor},
	})).require(t)
	path := "/open/v1/panorama-views/" + view.ID
	metric := metricsquery.PanoramaMetricQueryInput{Measures: []querymetrics.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}
	aggregateQuery := func(auth string) testworld.Query {
		return world.query(http.MethodPost, auth, "", func(string) (string, any) {
			return path + "/metrics:query", metric
		})
	}
	drilldownQuery := func(auth string, revision metricsquery.PanoramaReadRevision) testworld.Query {
		return world.query(http.MethodPost, auth, "nextCursor", func(cursor string) (string, any) {
			return path + "/metrics:drilldown", metricsquery.PanoramaMetricDrilldownInput{
				Query: &metric, Keys: []*string{}, MeasureID: "count", ViewRevision: revision,
				Limit: 1, Cursor: cursor,
			}
		})
	}
	checkAggregate := func(label, auth string, want int64) ([]testworld.Response, metricsquery.PanoramaReadRevision) {
		t.Helper()
		pages := captureAuthzWorld(t, label, aggregateQuery(auth), http.StatusOK, 1)
		var result metricsquery.PanoramaMetricResult
		if err := json.Unmarshal(pages[0].Body, &result); err != nil {
			t.Fatalf("%s: decode metric result: %v", label, err)
		}
		if !metricsquery.ValidPanoramaReadRevision(result.ViewRevision) || len(result.Buckets) != 1 || result.Buckets[0].RowCount != want {
			t.Fatalf("%s: want a read revision and one bucket of %d rows, got %s", label, want, pages[0].Body)
		}
		count := result.Buckets[0].Values["count"]
		if count == nil || *count != strconv.FormatInt(want, 10) {
			t.Fatalf("%s: want count %d, got %s", label, want, pages[0].Body)
		}
		return pages, result.ViewRevision
	}
	checkDrilldown := func(label, auth string, revision metricsquery.PanoramaReadRevision, want ...string) ([]testworld.Response, string) {
		t.Helper()
		pages := captureAuthzWorld(t, label, drilldownQuery(auth, revision), http.StatusOK, len(want))
		var firstCursor string
		for i, page := range pages {
			var result metricsquery.PanoramaMetricDrilldownPage
			if err := json.Unmarshal(page.Body, &result); err != nil {
				t.Fatalf("%s page %d: decode drilldown: %v", label, i+1, err)
			}
			if result.ViewRevision != revision || len(result.Items) != 1 || result.Items[0].Record.ID != want[i] {
				t.Fatalf("%s page %d: want revision %q and record %s, got %s", label, i+1, revision, want[i], page.Body)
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

	before, readerRevision := checkAggregate("project admin before hidden donor", world.reader, 2)
	beforePages, priorCursor := checkDrilldown("project admin drilldown before hidden donor", world.reader, readerRevision, first.ID, last.ID)
	_, ownerRevision := checkAggregate("owner before hidden donor", world.owner, 2)
	checkDrilldown("owner drilldown before hidden donor", world.owner, ownerRevision, first.ID, last.ID)

	// Change the hidden donor list and its stored revision without changing any visible input.
	sources := authzWorldResult(json.Marshal([]viewsmodel.PanoramaViewSource{visibleDonor, hiddenDonor})).require(t)
	updated := authzWorldResult(world.db.ExecContext(world.ctx, `UPDATE panorama_views
		SET settings=jsonb_set(settings, '{sources}', $4::jsonb), revision=revision+1
		WHERE (tenant_id,space_id,id)=($1,$2,$3)`,
		world.admin.TenantID, view.SpaceID, view.ID, string(sources))).require(t)
	if count := authzWorldResult(updated.RowsAffected()).require(t); count != 1 {
		t.Fatalf("expected to change exactly one panorama donor list, updated %d rows", count)
	}

	_, ownerAfter := checkAggregate("owner sees added donor", world.owner, 3)
	if ownerRevision == ownerAfter {
		t.Fatal("the owner's visible settings changed without changing the read revision")
	}
	oldOwnerSettings := drilldownQuery(world.owner, ownerRevision)
	captureAuthzWorld(t, "owner must reload changed donor settings", oldOwnerSettings, http.StatusConflict, 1)
	checkDrilldown("owner drilldown includes added donor", world.owner, ownerAfter, first.ID, hidden.ID, last.ID)
	after, _ := checkAggregate("project admin after hidden donor", world.reader, 2)
	afterPages, _ := checkDrilldown("project admin drilldown after hidden donor", world.reader, readerRevision, first.ID, last.ID)
	resumed := drilldownQuery(world.reader, readerRevision)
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
