package server_test

import (
	"math"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordNumberSeriesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createAPITestProjectInOwnSpace(t, world, actor, configmodel.CreateProjectInput{Name: "项目编号", TemplateID: "software"})
	must(t, err)
	create := func(projectID, kind, title, key string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, actor, projectID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}, key)
		must(t, err)
		return item
	}
	before := create(project.ID, "requirement", "已有工作项", "")
	if before.DisplayCode != "" {
		t.Fatalf("unconfigured project assigned display code %q", before.DisplayCode)
	}
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, actor), project.ID)
	must(t, err)
	config.RecordNumberSeries = []configmodel.RecordNumberSeries{{ID: "delivery", Prefix: "REQ", TypeIDs: []string{"task", "requirement", "bug"}}}
	config, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, actor), project.ID, projectContent(config))
	must(t, err)
	config.RecordNumberSeries = nil
	config, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, actor), project.ID, projectContent(config))
	must(t, err)
	if len(config.RecordNumberSeries) != 1 || config.RecordNumberSeries[0].Prefix != "REQ" {
		t.Fatalf("omitted numbering settings lost the current series: %+v", config.RecordNumberSeries)
	}
	invalid := config
	invalid.RecordNumberSeries = []configmodel.RecordNumberSeries{
		{ID: "first", Prefix: "REQ", TypeIDs: []string{"bug"}},
		{ID: "second", Prefix: "BUG", TypeIDs: []string{"bug"}},
	}
	if _, err := world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, actor), project.ID, projectContent(invalid)); err == nil {
		t.Fatal("accepted two series for the same type")
	}
	first := create(project.ID, "requirement", "需求编号", "numbered-create")
	replay := create(project.ID, "requirement", "需求编号", "numbered-create")
	if first.DisplayCode != "REQ-1" || replay.DisplayCode != first.DisplayCode || replay.ID != first.ID {
		t.Fatalf("first numbering and replay did not refer to the same work item: %+v / %+v", first, replay)
	}
	var eventCode, eventRecordID string
	must(t, db.QueryRowContext(ctx, `SELECT o.customer_payload #>> '{data,displayCode}', o.customer_payload #>> '{resource,id}'
		FROM event_outbox o WHERE o.tenant_id=$1 AND o.project_id=$2 AND o.event_type='work_item.created'
		AND o.payload #>> '{resource,id}'=$3`, actor.TenantID, project.ID, first.ID).Scan(&eventCode, &eventRecordID))
	if eventCode != first.DisplayCode || eventRecordID != first.ID {
		t.Fatalf("public event changed resource identity or omitted the business code: %q / %q", eventRecordID, eventCode)
	}

	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_numbered_create_event
		CHECK (event_type <> 'work_item.created') NOT VALID`)
	must(t, err)
	if _, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "中途失败"}, ""); err == nil {
		t.Fatal("expected a failed outbox write after number allocation")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_numbered_create_event`)
	must(t, err)
	children, err := world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, actor), project.ID, first.ID, "requirement_delivery", planningmodel.CreateTaskTemplateApplyInput{})
	must(t, err)
	var childCodes []string
	for _, child := range children.Items {
		childCodes = append(childCodes, child.DisplayCode)
	}
	slices.Sort(childCodes)
	if !slices.Equal(childCodes, []string{"REQ-2", "REQ-3"}) {
		t.Fatalf("task template lost shared series or consumed a rolled-back number: %v", childCodes)
	}
	afterFailure := create(project.ID, "bug", "继续发号", "")
	if afterFailure.DisplayCode != "REQ-4" {
		t.Fatalf("bug did not share the task and requirement sequence: %q", afterFailure.DisplayCode)
	}
	query := func(projectID, displayCode string) workitemquery.RecordQueryPage {
		t.Helper()
		page, err := world.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), projectID, workitemquery.RecordQueryInput{DisplayCode: displayCode})
		must(t, err)
		return page
	}
	page := query(project.ID, afterFailure.DisplayCode)
	if len(page.Items) != 1 || page.Items[0].ID != afterFailure.ID || page.Items[0].DisplayCode != afterFailure.DisplayCode {
		t.Fatalf("exact number query returned wrong row: %+v", page)
	}
	_, err = world.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, workitemquery.RecordQueryInput{DisplayCode: "REQ-04"})
	if err == nil {
		t.Fatal("accepted a display code with a noncanonical decimal number")
	}
	oldItem, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, actor), project.ID, before.ID)
	must(t, err)
	if oldItem.DisplayCode != "" {
		t.Fatalf("enabling the series changed a historical work item: %+v", oldItem)
	}

	template, err := projectfixture.CaptureTemplate(ctx, world.Definition, definitionActorForAPITest(t, actor), configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "可复用编号", DraftOnly: true})
	must(t, err)
	draft, err := world.Definition.TemplateDraft(ctx, definitionActorForAPITest(t, actor), template.ID)
	must(t, err)
	if !reflect.DeepEqual(draft.Configuration.RecordNumberSeries, config.RecordNumberSeries) {
		t.Fatalf("project draft lost numbering: %+v", draft.Configuration.RecordNumberSeries)
	}
	release, err := world.Definition.PublishTemplateDraft(ctx, definitionActorForAPITest(t, actor), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	copy, err := world.Definition.CreateProject(ctx, definitionActorForAPITest(t, actor), configmodel.CreateProjectInput{
		Name: "模板编号计数独立", TemplateID: template.ID, TemplateRevision: release.Revision, SpaceID: template.SpaceID,
	})
	must(t, err)
	copiedItem := create(copy.ID, "bug", "复制项目重新计数", "")
	copyPage := query(copy.ID, copiedItem.DisplayCode)
	if copiedItem.DisplayCode != "REQ-1" || len(copyPage.Items) != 1 || copyPage.Items[0].ID != copiedItem.ID {
		t.Fatalf("template copied a live counter or query escaped project scope: %+v", copyPage)
	}

	config.RecordNumberSeries = []configmodel.RecordNumberSeries{}
	config, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, actor), project.ID, projectContent(config))
	must(t, err)
	if fresh := create(project.ID, "bug", "关闭编号后的工作项", ""); fresh.DisplayCode != "" {
		t.Fatalf("disabled series kept allocating %q", fresh.DisplayCode)
	}
	archived, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, afterFailure.ID, lifecycleFixtureRevision(t, world, actor, project.ID, afterFailure.ID), true)
	must(t, err)
	if archived.DisplayCode != "REQ-4" || len(query(project.ID, "REQ-4").Items) != 0 {
		t.Fatalf("archive changed numbering or exposed an archived result: %+v", archived)
	}
	restored, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, afterFailure.ID, lifecycleFixtureRevision(t, world, actor, project.ID, afterFailure.ID), false)
	must(t, err)
	if restored.DisplayCode != "REQ-4" {
		t.Fatalf("restore changed the historical business number: %+v", restored)
	}
	config.RecordNumberSeries = []configmodel.RecordNumberSeries{{ID: "retake", Prefix: "REQ", TypeIDs: []string{"bug"}}}
	if _, err := world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, actor), project.ID, projectContent(config)); err == nil {
		t.Fatal("accepted historical prefix reuse by a different series")
	}
	config.RecordNumberSeries = []configmodel.RecordNumberSeries{{ID: "delivery", Prefix: "BUG", TypeIDs: []string{"bug"}}}
	if _, err := world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, actor), project.ID, projectContent(config)); err == nil {
		t.Fatal("accepted an edit of the series' immutable prefix")
	}
	config.RecordNumberSeries[0].Prefix = "REQ"
	_, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, actor), project.ID, projectContent(config))
	must(t, err)
	if fresh := create(project.ID, "bug", "继续原计数", ""); fresh.DisplayCode != "REQ-5" {
		t.Fatalf("re-enabled series restarted instead of resuming: %q", fresh.DisplayCode)
	}
	type allocation struct {
		item workitemmodel.Record
		err  error
	}
	started := make(chan struct{})
	issued := make(chan allocation, 2)
	for _, title := range []string{"并行一", "并行二"} {
		go func() {
			<-started
			item, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title}, "")
			issued <- allocation{item, err}
		}()
	}
	close(started)
	var issuedCodes []string
	for range cap(issued) {
		result := <-issued
		must(t, result.err)
		issuedCodes = append(issuedCodes, result.item.DisplayCode)
	}
	slices.Sort(issuedCodes)
	if !slices.Equal(issuedCodes, []string{"REQ-6", "REQ-7"}) {
		t.Fatalf("concurrent creates repeated or skipped a business number: %v", issuedCodes)
	}
	_, err = db.ExecContext(ctx, `UPDATE project_record_number_series SET next_number=$3
		WHERE (tenant_id,project_id,id)=($1,$2,'delivery')`, actor.TenantID, project.ID, int64(math.MaxInt64-1))
	must(t, err)
	if last := create(project.ID, "bug", "最大号码", ""); last.DisplayCode != "REQ-9223372036854775806" {
		t.Fatalf("incorrect last representable number: %q", last.DisplayCode)
	}
	_, err = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "号码耗尽"}, "")
	requireDomainError(t, err, http.StatusConflict, "record_number_series_exhausted")
}
