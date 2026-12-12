package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	querymetrics "ones.local/backend/internal/app/query/metrics"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/metricsfixture"
)

func TestAuthorizationDetailMetricRevisionNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const typeID, relationID = "ticket-world", "chart-links"
	draft := authzWorldResult(world.definitions.ProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID)).require(t)
	draft.Configuration.Relations = append(draft.Configuration.Relations, configmodel.Relation{
		ID: relationID, Name: "Chart links", ReverseName: "Chart anchor", SourceTypeID: typeID, TargetTypeID: typeID,
	})
	for i := range draft.Configuration.Types {
		if draft.Configuration.Types[i].ID == typeID {
			draft.Configuration.Types[i].DetailMetricCharts = []configmodel.ProjectDetailMetricChart{{
				Key: "linked-count", Name: "Linked count",
				Source:  configmodel.ProjectDetailMetricSource{Kind: "relation", RelationID: relationID, Direction: "forward"},
				Query:   viewscontract.PanoramaMetricQueryInput{Measures: []viewscontract.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
				Display: viewscontract.MetricChartDisplay{Type: "table"},
			}}
		}
	}
	saved := authzWorldResult(world.definitions.SaveProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.SaveProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
			Configuration: draft.Configuration})).require(t)
	authzWorldResult(world.definitions.PublishProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.PublishProjectDefinitionDraftInput{Revision: saved.Revision, BaseProjectRevision: saved.BaseProjectRevision})).require(t)
	anchor := world.ticket("Detail chart anchor", "Private anchor note", "1", false)
	first := world.ticket("Detail chart candidate", "Private candidate note", "2", false)
	second := world.ticket("Detail chart second candidate", "", "3", false)
	for _, candidate := range []workitemcontract.Record{first, second} {
		authzWorldResult(world.workItems.CreateLink(world.ctx, workItemActorForAPITest(t, world.admin), world.project.ID,
			workitemcontract.Link{RelationID: relationID, SourceID: anchor.ID, TargetID: candidate.ID})).require(t)
	}
	editorCaller := authzWorldResult(metricsfixture.MemberCaller(world.editor.TenantID, world.editor.MemberID)).require(t)
	charts := authzWorldResult(metricsfixture.New(world.db).RecordDetailMetricCharts(world.ctx, editorCaller, world.project.ID, anchor.ID)).require(t)
	if len(charts) != 1 || !charts[0].Available {
		t.Fatalf("reader cannot access the chart fixture: %+v", charts)
	}
	base := "/open/v1/projects/" + world.project.ID + "/records/"
	chartPath := base + anchor.ID + "/charts/" + charts[0].ID
	query := world.query(http.MethodPost, world.reader, "", func(string) (string, any) { return chartPath + ":query", nil })
	aggregates := captureAuthzWorld(t, "initial detail chart", query, http.StatusOK, 1)
	var aggregate querymetrics.RecordDetailMetricChartResult
	if err := json.Unmarshal(aggregates[0].Body, &aggregate); err != nil || !aggregate.RecordRevision.Valid() ||
		len(aggregate.Buckets) != 1 || aggregate.Buckets[0].RowCount != 2 {
		t.Fatalf("invalid aggregate fixture: %v, %s", err, aggregates[0].Body)
	}
	input := querymetrics.RecordDetailMetricChartDrilldownInput{
		Keys: []*string{}, MeasureID: "count", DefinitionRevision: aggregate.DefinitionRevision,
		RecordRevision: aggregate.RecordRevision, ChartRevision: aggregate.ChartRevision, Limit: 1,
	}
	drilldownPath := chartPath + ":drilldown"
	drilldown := world.query(http.MethodPost, world.reader, "nextCursor", func(cursor string) (string, any) {
		request := input
		request.Cursor = cursor
		return drilldownPath, request
	})
	before := captureAuthzWorld(t, "initial detail chart drilldown", drilldown, http.StatusOK, 2)
	var firstPage querymetrics.RecordDetailMetricChartDrilldownPage
	if err := json.Unmarshal(before[0].Body, &firstPage); err != nil || firstPage.NextCursor == "" ||
		len(firstPage.Items) != 1 || !firstPage.Items[0].Record.Revision.Valid() {
		t.Fatalf("invalid drilldown fixture: %v, %s", err, before[0].Body)
	}
	for _, record := range []workitemcontract.Record{anchor, first} {
		path := base + record.ID
		current := configurationHTTPDecode[domainworkitem.WorkItemSnapshot](world.http, http.MethodGet, path, world.owner, nil, http.StatusOK)
		changed := configurationHTTPDecode[domainworkitem.WorkItemSnapshot](world.http, http.MethodPatch, path, world.owner, map[string]any{
			"revision": current.Revision, "values": map[string]string{"notes-world": "Changed private note"},
		}, http.StatusOK)
		if changed.Revision == current.Revision {
			t.Fatalf("fixture PATCH did not change the owner's revision for %s", record.ID)
		}
	}
	if err := testworld.Equal(aggregates, captureAuthzWorld(t, "after hidden edit aggregate", query, http.StatusOK, 1)); err != nil {
		t.Fatal(err)
	}
	if err := testworld.Equal(before, captureAuthzWorld(t, "after hidden edit drilldown", drilldown, http.StatusOK, 2)); err != nil {
		t.Fatal(err)
	}
	visible := configurationHTTPDecode[domainworkitem.WorkItemSnapshot](world.http, http.MethodPatch, base+anchor.ID, world.reader,
		map[string]any{"revision": input.RecordRevision, "title": "Changed visible title"}, http.StatusOK)
	if querymetrics.WorkItemRevision(visible.Revision) == input.RecordRevision {
		t.Fatal("visible edit did not invalidate the anchor revision")
	}
	oldRevision := world.http.request(http.MethodPost, drilldownPath, world.reader, input, http.StatusConflict)
	if !strings.Contains(string(oldRevision), `"code":"stale_revision"`) {
		t.Fatalf("stale work item revision was not rejected: %s", oldRevision)
	}
	input.RecordRevision, input.Cursor = querymetrics.WorkItemRevision(visible.Revision), firstPage.NextCursor
	oldCursor := world.http.request(http.MethodPost, drilldownPath, world.reader, input, http.StatusConflict)
	if !strings.Contains(string(oldCursor), `"code":"stale_query_cursor"`) {
		t.Fatalf("fresh revision accepted an old cursor: %s", oldCursor)
	}
}
