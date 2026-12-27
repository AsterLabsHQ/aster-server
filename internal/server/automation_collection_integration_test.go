package server_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationCollectionCalendarOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	for _, test := range []struct {
		name, schedule, active, observed, last, date, instant string
		upcoming                                              bool
	}{
		{"ISO weekly anchor", `{"frequency":"week","every":2,"weekday":1,"startDate":"2030-01-03","localTime":"09:00","timeZone":"UTC"}`,
			"2030-01-01T00:00:00Z", "2030-01-03T00:00:00Z", "", "2030-01-14", "2030-01-14T09:00:00Z", true},
		{"weekly missed slots coalesce", `{"frequency":"week","every":2,"weekday":1,"startDate":"2030-01-03","localTime":"09:00","timeZone":"UTC"}`,
			"2030-01-01T00:00:00Z", "2030-02-05T00:00:00Z", "", "2030-01-28", "2030-01-28T09:00:00Z", false},
		{"monthly skips a missing day", `{"frequency":"month","every":1,"monthDay":31,"startDate":"2030-01-01","localTime":"09:00","timeZone":"UTC"}`,
			"2030-01-01T00:00:00Z", "2030-02-01T00:00:00Z", "", "2030-03-31", "2030-03-31T09:00:00Z", true},
		{"last day in a leap year", `{"frequency":"month","every":1,"monthDay":-1,"startDate":"2032-01-30","endDate":"2032-02-29","localTime":"08:00","timeZone":"Asia/Shanghai"}`,
			"2032-01-01T00:00:00Z", "2032-03-01T00:00:00Z", "2032-01-31", "2032-02-29", "2032-02-29T00:00:00Z", false},
		{"end date leaves no future occurrence", `{"frequency":"day","every":1,"startDate":"2030-01-01","endDate":"2030-01-03","localTime":"09:00","timeZone":"UTC"}`,
			"2030-01-01T00:00:00Z", "2030-01-03T10:00:00Z", "", "", "", true},
		{"elapsed preactivation slot is ignored", `{"frequency":"day","every":1,"startDate":"2030-01-01","localTime":"09:00","timeZone":"UTC"}`,
			"2030-01-01T10:00:00Z", "2030-01-01T12:00:00Z", "", "", "", false},
		{"same civil date stays consumed after a clock change", `{"frequency":"day","every":1,"startDate":"2030-01-01","localTime":"13:00","timeZone":"UTC"}`,
			"2030-01-01T00:00:00Z", "2030-01-03T14:00:00Z", "2030-01-03", "2030-01-04", "2030-01-04T13:00:00Z", true},
		{"daylight saving changes preserve local hour", `{"frequency":"day","every":1,"startDate":"2030-03-09","localTime":"08:00","timeZone":"America/New_York"}`,
			"2030-03-08T00:00:00Z", "2030-03-10T00:00:00Z", "2030-03-09", "2030-03-10", "2030-03-10T12:00:00Z", true},
		{"impossible monthly cycle terminates", `{"frequency":"month","every":12,"monthDay":31,"startDate":"2030-02-01","localTime":"08:00","timeZone":"UTC"}`,
			"2030-02-01T00:00:00Z", "2030-02-01T00:00:00Z", "", "", "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var date string
			var instant time.Time
			err := db.QueryRowContext(ctx, `SELECT to_char(local_date,'YYYY-MM-DD'), scheduled_for
				FROM automation_collection_occurrence($1::jsonb, $2::timestamptz, $3::timestamptz, NULLIF($4,'')::date, $5)`,
				test.schedule, test.active, test.observed, test.last, test.upcoming).Scan(&date, &instant)
			if test.date == "" && errors.Is(err, sql.ErrNoRows) {
				return
			}
			must(t, err)
			if date != test.date || instant.UTC().Format(time.RFC3339) != test.instant {
				t.Fatalf("got %s at %v, want %s at %s", date, instant, test.date, test.instant)
			}
		})
	}
}

func TestAutomationCollectionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "周期集合自动化")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	definition.Fields = append(definition.Fields,
		configmodel.ProjectField{ID: "eligible", Key: "eligible", Name: "需要处理", Kind: "boolean"},
		configmodel.ProjectField{ID: "sealed", Key: "sealed", Name: "限制可见", Kind: "boolean"},
	)
	definition.Types[1].FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: "eligible"}, {FieldID: "sealed"}}
	definition.Types[1].VisibilityRules = []configmodel.WorkItemVisibilityRule{{ID: "sealed-items", Name: "限制可见性", Match: "all", Participants: true,
		Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "sealed", Operator: "equals", Value: json.RawMessage("true")}}}}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "周期条件筛选验收", SpaceID: space.ID}, definition)
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := automationmodel.ExecutorScopes()
	installed := installAutomationApp(t, world, admin, project, "周期集合执行者", "editor", scopes)
	server := memberTestHandler(t, world, admin, api.Config{})
	const ruleID = "matching-collection"
	path := "/open/v1/projects/" + project.ID + "/automation-rules/" + ruleID
	request := func(method, suffix string, body any, expected int) []byte {
		t.Helper()
		var content []byte
		if body != nil {
			var err error
			content, err = json.Marshal(body)
			must(t, err)
		}
		req := httptest.NewRequest(method, path+suffix, bytes.NewReader(content))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != expected {
			t.Fatalf("%s %s: status %d, want %d: %s", method, suffix, res.Code, expected, res.Body)
		}
		return res.Body.Bytes()
	}
	create := func(title, eligible, sealed string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: title,
			Values: map[string]json.RawMessage{"eligible": json.RawMessage(eligible), "sealed": json.RawMessage(sealed)}}, "")
		must(t, err)
		return record
	}
	first := create("最早命中", "true", "false")
	if _, err := db.ExecContext(ctx, `UPDATE records SET collection_position=DEFAULT
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, first.ID); err == nil {
		t.Fatal("the record enrollment position could be replaced")
	}
	for i := range 52 {
		create(fmt.Sprintf("不符合条件 %d", i), "false", "false")
	}
	last := create("跨扫描批次命中", "true", "false")
	withdrawn := create("打开批次后不再符合条件", "true", "false")
	create("执行应用无权查看", "true", "true")
	archived := create("归档的工作项", "true", "false")
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, world, admin, project.ID, archived.ID), true)
	must(t, err)
	day := time.Now().UTC().AddDate(0, 0, 4).Truncate(24 * time.Hour)
	schedule := map[string]any{"frequency": "day", "every": 1, "startDate": day.Format(time.DateOnly), "localTime": "08:00", "timeZone": "UTC"}
	input := map[string]any{
		"name": "按日处理符合条件的工作项", "installationId": installed.Installation.ID, "enabled": true,
		"trigger": map[string]any{"eventType": "automation.collection_scheduled", "typeId": "issue", "collection": schedule},
		"actions": []map[string]any{{"kind": "create_record", "typeId": "issue", "title": "批次创建的工作项", "values": map[string]any{"eligible": true}}},
	}
	request(http.MethodPut, "", input, http.StatusBadRequest)
	input["conditions"] = []map[string]any{{"fieldId": "eligible", "operator": "eq", "value": true}}
	var rule automationmodel.AutomationRule
	must(t, json.Unmarshal(request(http.MethodPut, "", input, http.StatusOK), &rule))
	var preview automationmodel.AutomationCollectionPreview
	must(t, json.Unmarshal(request(http.MethodGet, "/collection-preview", nil, http.StatusOK), &preview))
	firstSlot := day.Add(8 * time.Hour)
	sampleIDs := []string{}
	for _, sample := range preview.Samples {
		sampleIDs = append(sampleIDs, sample.RecordID)
	}
	expected := []string{first.ID, last.ID}
	slices.Sort(expected)
	previewExpected := append(slices.Clone(expected), withdrawn.ID)
	slices.Sort(previewExpected)
	slices.Sort(sampleIDs)
	if preview.NextScheduledFor == nil || !preview.NextScheduledFor.Equal(firstSlot) || preview.Truncated || !slices.Equal(sampleIDs, previewExpected) {
		t.Fatalf("preview did not respect the effective matching set and clock: %+v", preview)
	}
	next := func(at time.Time) bool {
		t.Helper()
		advanced, err := world.Automation.RunNextAutomationCollection(ctx, at)
		must(t, err)
		return advanced
	}
	drain := func(at time.Time) {
		t.Helper()
		for range 8 {
			if !next(at) {
				return
			}
		}
		t.Fatalf("worker never drained at %s", at)
	}
	batches := func() []automationmodel.AutomationCollectionBatch {
		t.Helper()
		var page automationmodel.AutomationCollectionBatchPage
		must(t, json.Unmarshal(request(http.MethodGet, "/collection-batches", nil, http.StatusOK), &page))
		return page.Items
	}
	if next(firstSlot.Add(-time.Microsecond)) || len(batches()) != 0 || !next(firstSlot) {
		t.Fatal("batch start did not honor the exact scheduled boundary")
	}
	opened := batches()
	if len(opened) != 1 || opened[0].Status != "running" || opened[0].MatchedCount != 0 {
		t.Fatalf("schedule did not expose a new in-progress batch: %+v", opened)
	}
	create("批次打开后创建，不应纳入", "true", "false")
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, withdrawn.ID, workitemtx.UpdateRecordTxInput{
		Revision: withdrawn.Revision, Values: map[string]json.RawMessage{"eligible": json.RawMessage("false")},
	})
	must(t, err)
	input["expectedRevision"] = rule.Revision
	schedule["localTime"] = "13:00"
	var changed automationmodel.AutomationRule
	must(t, json.Unmarshal(request(http.MethodPut, "", input, http.StatusOK), &changed))
	request(http.MethodGet, fmt.Sprintf("/collection-preview?expectedRevision=%d", rule.Revision), nil, http.StatusConflict)
	workers := make(chan error, 4)
	for range cap(workers) {
		go func() {
			_, err := world.Automation.RunNextAutomationCollection(ctx, firstSlot.Add(5*time.Hour))
			workers <- err
		}()
	}
	for range cap(workers) {
		must(t, <-workers)
	}
	drain(firstSlot.Add(5 * time.Hour))
	completed := batches()
	if len(completed) != 1 || completed[0].ID != opened[0].ID || completed[0].RuleRevision != rule.Revision ||
		completed[0].Status != "completed" || completed[0].OccurrenceDate != day.Format(time.DateOnly) ||
		completed[0].MatchedCount != 2 || completed[0].SucceededCount != 2 || completed[0].FailedCount != 0 || completed[0].SkippedCount != 0 {
		t.Fatalf("batch lost its immutable clock/definition, membership or counts: %+v", completed)
	}
	var receipts automationmodel.AutomationRunPage
	must(t, json.Unmarshal(request(http.MethodGet, "/runs", nil, http.StatusOK), &receipts))
	sourceIDs := []string{}
	for _, run := range receipts.Items {
		if run.CollectionBatchID != completed[0].ID || run.RuleRevision != rule.Revision || run.EventID != "" || run.ResultRecordID == "" ||
			run.ScheduledFor == nil || !run.ScheduledFor.Equal(firstSlot) || run.Status != "succeeded" {
			t.Fatalf("invalid collection execution provenance: %+v", run)
		}
		sourceIDs = append(sourceIDs, run.SourceRecordID)
	}
	slices.Sort(sourceIDs)
	if !slices.Equal(sourceIDs, expected) {
		t.Fatalf("batch executed %v, expected %v", sourceIDs, expected)
	}

	secondSlot := day.AddDate(0, 0, 1).Add(13 * time.Hour)
	if !next(secondSlot) {
		t.Fatal("new clock did not open the next local date")
	}
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installed.Installation.ID, project.ID))
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installed.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	drain(secondSlot)
	canceled := batches()
	if len(canceled) != 2 || canceled[0].RuleRevision != changed.Revision || canceled[0].Status != "canceled" || canceled[0].MatchedCount != 0 {
		t.Fatalf("revoked executor continued an open batch: %+v", canceled)
	}
	var page automationmodel.AutomationCollectionBatchPage
	must(t, json.Unmarshal(request(http.MethodGet, "/collection-batches?limit=1", nil, http.StatusOK), &page))
	if len(page.Items) != 1 || page.Items[0].ID != canceled[0].ID || page.NextCursor != canceled[0].ID {
		t.Fatalf("invalid collection history first page: %+v", page)
	}
	var continuation automationmodel.AutomationCollectionBatchPage
	must(t, json.Unmarshal(request(http.MethodGet, "/collection-batches?limit=1&cursor="+page.NextCursor, nil, http.StatusOK), &continuation))
	if len(continuation.Items) != 1 || continuation.Items[0].ID != completed[0].ID || continuation.NextCursor != "" {
		t.Fatalf("collection history did not continue at the original batch: %+v", continuation)
	}
	request(http.MethodGet, "/collection-batches?cursor="+first.ID, nil, http.StatusBadRequest)
	must(t, json.Unmarshal(request(http.MethodGet, "/runs", nil, http.StatusOK), &receipts))
	if len(receipts.Items) != 2 {
		t.Fatalf("canceled batch unexpectedly executed work: %+v", receipts.Items)
	}
}
