package workitem_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

type batchUpdateFixture struct {
	*projectfixture.World
	trace    *pgfixture.QueryTrace
	actor    workitemmodel.Actor
	project  string
	revision int64
}

func newBatchUpdateFixture(t *testing.T) batchUpdateFixture {
	t.Helper()
	ctx := t.Context()
	trace := &pgfixture.QueryTrace{}
	world := projectfixture.New(pgfixture.OpenWithTracer(t, ctx, trace))
	owner, err := authz.NewMemberSubject(schema.DemoTenantID, schema.DemoMemberID)
	mustWI(t, err)
	actor := configmodel.Actor{Subject: owner}
	space, err := world.Definition.CreateSpace(ctx, actor, "批量更新对照")
	mustWI(t, err)
	fields := []configmodel.ProjectFieldBinding{{FieldID: "notes"}, {FieldID: "launch"}, {FieldID: "body"}, {FieldID: "labels"}, {FieldID: "reviewers"}, {FieldID: "channels"}}
	one := 1
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, actor,
		configmodel.CreateProjectInput{Name: "批量更新对照", SpaceID: space.ID}, configmodel.ProjectDefinition{
			Revision: 1,
			Fields: []configmodel.ProjectField{
				{ID: "notes", Key: "notes", Name: "备注", Kind: "text"},
				{ID: "launch", Key: "launch", Name: "上线日期", Kind: "date"},
				{ID: "body", Key: "body", Name: "说明", Kind: "rich_text"},
				{ID: "labels", Key: "labels", Name: "标签", Kind: "tags"},
				{ID: "reviewers", Key: "reviewers", Name: "评审员", Kind: "multi_member"},
				{ID: "channels", Key: "channels", Name: "渠道", Kind: "multi_select", Options: []configmodel.Option{{ID: "web", Label: "网页"}, {ID: "mobile", Label: "移动端"}}},
			},
			Types: []configmodel.ProjectWorkItemType{
				{ID: "story", Key: "story", Name: "需求", FieldBindings: fields},
				{ID: "bug", Key: "bug", Name: "缺陷", FieldBindings: fields},
				{ID: "iteration", Key: "iteration", Name: "迭代", WorkflowIDs: []string{"iter-flow"}, DefaultWorkflowID: "iter-flow",
					Sprint: &configmodel.SprintSettings{ItemRelationIDs: []string{"stories", "issues"}}},
			},
			Workflows: []configmodel.ProjectWorkflow{{
				ID: "iter-flow", Key: "iter-flow", Name: "迭代流程", InitialStatusID: "planned",
				Statuses:    []configmodel.WorkflowStatus{{ID: "planned", Name: "计划", Category: "todo"}, {ID: "active", Name: "执行", Category: "in_progress"}, {ID: "done", Name: "结束", Category: "done"}},
				Transitions: []configmodel.ProjectWorkflowTransition{{From: "planned", To: "active"}, {From: "active", To: "done"}},
			}},
			Relations: []configmodel.Relation{
				{ID: "stories", Name: "迭代需求", ReverseName: "所属迭代", SourceTypeID: "iteration", TargetTypeID: "story", TargetMax: &one},
				{ID: "issues", Name: "缺陷迭代", ReverseName: "迭代缺陷", SourceTypeID: "bug", TargetTypeID: "iteration", SourceMax: &one, TargetMax: &one},
			},
		})
	mustWI(t, err)
	_, err = world.Definition.SetProjectMember(ctx, actor, project.ID, "zhou", "editor")
	mustWI(t, err)
	config, err := world.Definition.Config(ctx, actor, project.ID)
	mustWI(t, err)
	return batchUpdateFixture{World: world, trace: trace, actor: workitemmodel.Actor{Subject: owner}, project: project.ID, revision: config.Revision}
}

func (f batchUpdateFixture) create(t *testing.T, kind string) workitemmodel.WorkItemBatchItem {
	t.Helper()
	ctx := t.Context()
	record, err := f.WorkItems.CreateWorkItem(ctx, f.actor, f.project, workitemmodel.CreateWorkItemInput{
		TypeID: kind, Title: "原标题", Values: map[string]json.RawMessage{
			"notes": json.RawMessage(`"原值"`), "launch": json.RawMessage(`"2030-01-02"`), "body": json.RawMessage(`"**原文**"`),
		},
	}, "")
	mustWI(t, err)
	current, err := f.WorkItems.Record(ctx, f.actor, f.project, record.ID)
	mustWI(t, err)
	return workitemmodel.WorkItemBatchItem{ID: record.ID, Revision: current.WorkItemRevision}
}

// Compare independent records by position, excluding generated IDs and timestamps.
func (f batchUpdateFixture) snapshot(t *testing.T, ids []string) string {
	t.Helper()
	var snapshot string
	mustWI(t, f.DB().QueryRowContext(t.Context(), `WITH targets AS (
		SELECT id, n FROM unnest($3::uuid[]) WITH ORDINALITY AS target(id, n)
	)
	SELECT jsonb_build_object(
		'records', (SELECT jsonb_agg(jsonb_build_object(
			'row', jsonb_build_array(r.type_id, r.title, r.attributes, r.planned_due_date, r.revision),
			'assignees', (SELECT jsonb_agg(member_id ORDER BY member_id) FROM record_assignees
				WHERE (tenant_id,project_id,record_id)=($1,$2,r.id)),
			'clocks', (SELECT jsonb_object_agg(field_id,generation) FROM record_field_clocks
				WHERE (tenant_id,project_id,record_id)=($1,$2,r.id)),
			'dates', (SELECT jsonb_object_agg(field_id,value_date) FROM automation_record_date_values
				WHERE (tenant_id,project_id,record_id)=($1,$2,r.id)),
			'search', (SELECT jsonb_agg(jsonb_build_array(fragment_kind,fragment_id,content,pinyin,initials)
				ORDER BY fragment_kind,fragment_id) FROM search_documents
				WHERE (tenant_id,project_id,object_kind,object_id)=($1,$2,'work_item',r.id::text)),
			'notifications', (SELECT jsonb_agg(jsonb_build_array(kind,recipient_member_id,event_type)
				ORDER BY kind,recipient_member_id) FROM member_personal_notifications
				WHERE (tenant_id,project_id,record_id)=($1,$2,r.id))
		) ORDER BY t.n) FROM targets t JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,t.id)),
		'events', (SELECT jsonb_agg(jsonb_build_array(t.n,a.event_type,a.resource_revision,a.actor_member_id,
			a.details,a.private_changes,o.payload->'data',o.customer_visible,o.customer_payload->'data') ORDER BY o.position)
			FROM targets t JOIN audit_events a ON (a.tenant_id,a.project_id,a.resource_type,a.resource_id)=($1,$2,'work_item',t.id::text)
			JOIN event_outbox o ON o.event_id=a.id WHERE a.event_type<>'work_item.created')
	)::text`, f.actor.TenantID(), f.project, ids).Scan(&snapshot))
	return snapshot
}

func TestRecordBatchUpdateMatchesSingleUpdatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	f := newBatchUpdateFixture(t)
	title := "更新后的标题"
	rows := []workitemmodel.RecordBatchUpdateItem{
		{Title: &title, AssigneeIDs: &workitemmodel.RecordBatchAssigneeChange{Set: []string{"zhou"}}, Schedule: &workitemmodel.Schedule{DueDate: "2030-02-01"},
			Values: map[string]workitemmodel.RecordBatchFieldChange{"notes": {Set: json.RawMessage(`"新值"`)}, "launch": {Set: json.RawMessage(`"2030-01-31"`)}}},
		{Values: map[string]workitemmodel.RecordBatchFieldChange{"notes": {Set: json.RawMessage(`null`)}, "body": {Set: json.RawMessage(`"**新内容**"`)}, "launch": {Set: json.RawMessage(`null`)}}},
		{Title: &title},
		{Values: map[string]workitemmodel.RecordBatchFieldChange{"notes": {Set: json.RawMessage(`"原值"`)}}},
	}
	singles := make(map[string]workitemmodel.WorkItemBatchItem)
	for i, kind := range []string{"story", "bug", "story", "bug"} {
		item := f.create(t, kind)
		rows[i].ID, rows[i].Revision = item.ID, item.Revision
		singles[item.ID] = f.create(t, kind)
	}
	slices.SortFunc(rows, func(a, b workitemmodel.RecordBatchUpdateItem) int { return strings.Compare(a.ID, b.ID) })
	var batchIDs, singleIDs []string
	for _, row := range rows {
		item := singles[row.ID]
		var values map[string]json.RawMessage
		if row.Values != nil {
			values = make(map[string]json.RawMessage)
			for id, change := range row.Values {
				values[id] = change.Set
			}
		}
		var assigned []string
		if row.AssigneeIDs != nil {
			assigned = row.AssigneeIDs.Set
		}
		_, err := f.WorkItems.UpdateWorkItem(ctx, f.actor, f.project, item.ID, workitemmodel.UpdateWorkItemInput{
			Revision: item.Revision, ExpectedConfigRevision: &f.revision, Title: row.Title, Values: values,
			AssigneeIDs: assigned, Schedule: row.Schedule,
		})
		mustWI(t, err)
		batchIDs, singleIDs = append(batchIDs, row.ID), append(singleIDs, item.ID)
	}
	// Request order must not change the order seen by automation.
	slices.Reverse(rows)
	input := workitemmodel.RecordBatchUpdateInput{ExpectedConfigRevision: f.revision, Items: rows, IdempotencyKey: "compare"}
	before := f.snapshot(t, batchIDs)
	preview, err := f.WorkItems.PreviewRecordBatchUpdate(ctx, f.actor, f.project, input)
	mustWI(t, err)
	if !preview.CanApply {
		t.Fatalf("unexpected rejection: %+v", preview)
	}
	input.PreviewHash = preview.PreviewHash
	apply := func() (workitemmodel.WorkItemBatchResult, error) {
		return f.WorkItems.ApplyRecordBatchUpdate(ctx, f.actor, f.project, input)
	}
	// A failed search flush must also roll back dates, events and the receipt.
	execWI(t, f.DB(), `ALTER TABLE search_documents ADD CONSTRAINT reject_batch_text CHECK (object_kind <> 'work_item') NOT VALID`)
	_, err = apply()
	execWI(t, f.DB(), `ALTER TABLE search_documents DROP CONSTRAINT reject_batch_text`)
	if err == nil || !strings.Contains(err.Error(), "reject_batch_text") || f.snapshot(t, batchIDs) != before {
		t.Fatalf("search failure did not roll back the batch: %v", err)
	}
	result, err := apply()
	mustWI(t, err)
	if result.ConfigRevision != f.revision || len(result.Items) != len(batchIDs) {
		t.Fatalf("unexpected batch result: %+v", result)
	}
	for i, item := range result.Items {
		current, err := f.WorkItems.Record(ctx, f.actor, f.project, batchIDs[i])
		mustWI(t, err)
		if item.ID != current.ID || item.Revision != current.WorkItemRevision {
			t.Fatalf("receipt %d = %+v, want %s at %s", i, item, current.ID, current.WorkItemRevision)
		}
	}
	replayed, err := apply()
	mustWI(t, err)
	if !reflect.DeepEqual(result, replayed) {
		t.Fatalf("receipt changed on replay: %+v", replayed)
	}
	if got, want := f.snapshot(t, batchIDs), f.snapshot(t, singleIDs); got != want {
		t.Fatalf("batch = %s\nsingles = %s", got, want)
	}
}

func TestBatchPreviewReadsMixedTypesTogetherOnPostgres(t *testing.T) {
	ctx := t.Context()
	f := newBatchUpdateFixture(t)
	subject, err := authz.NewMemberSubject(schema.DemoTenantID, "zhou")
	mustWI(t, err)
	editor := workitemmodel.Actor{Subject: subject}
	var rows []workitemmodel.RecordBatchUpdateItem
	for _, kind := range []string{"story", "bug", "bug", "story", "story", "bug"} {
		item := f.create(t, kind)
		current, err := f.WorkItems.Record(ctx, editor, f.project, item.ID)
		mustWI(t, err)
		rows = append(rows, workitemmodel.RecordBatchUpdateItem{
			ID: item.ID, Revision: current.WorkItemRevision,
			Values: map[string]workitemmodel.RecordBatchFieldChange{
				"reviewers": {Add: []string{"zhou"}},
				"notes":     {Set: json.RawMessage(`"修订"`)},
			},
		})
	}
	preview := func(n int, allowed bool) int {
		t.Helper()
		queries, err := f.trace.Capture(func() error {
			result, err := f.WorkItems.PreviewRecordBatchUpdate(ctx, editor, f.project,
				workitemmodel.RecordBatchUpdateInput{ExpectedConfigRevision: f.revision, Items: rows[:n]})
			if err == nil && (result.CanApply != allowed || len(result.Items) != n) {
				t.Fatalf("unexpected preview for %d rows: %+v", n, result)
			}
			return err
		})
		mustWI(t, err)
		actions := 0
		for _, query := range queries {
			if strings.Contains(query.SQL, "SELECT r.id, kind.action_policy") {
				actions++
			}
		}
		if actions != 1 {
			t.Fatalf("read action policies %d times for %d rows", actions, n)
		}
		return len(queries)
	}
	if one, many := preview(1, true), preview(len(rows), true); one != many {
		t.Fatalf("preview grew from %d statements to %d", one, many)
	}
	rows[1].Values["reviewers"] = workitemmodel.RecordBatchFieldChange{Add: []string{"missing"}}
	preview(len(rows), false)
	for i := range rows {
		rows[i].Values = map[string]workitemmodel.RecordBatchFieldChange{"missing-field": {Set: json.RawMessage("null")}}
	}
	if one, many := preview(1, false), preview(len(rows), false); one != many {
		t.Fatalf("missing policy lookups grew from %d statements to %d", one, many)
	}
}
