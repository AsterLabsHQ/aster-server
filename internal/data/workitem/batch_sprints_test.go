package workitem_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func (f batchUpdateFixture) sprint(t *testing.T, title string, statuses ...string) string {
	t.Helper()
	ctx := t.Context()
	r, err := f.WorkItems.CreateWorkItem(ctx, f.actor, f.project, workitemmodel.CreateWorkItemInput{TypeID: "iteration", Title: title}, "")
	mustWI(t, err)
	for _, status := range statuses {
		current, err := f.WorkItems.Record(ctx, f.actor, f.project, r.ID)
		mustWI(t, err)
		_, err = f.WorkItems.UpdateWorkItem(ctx, f.actor, f.project, r.ID, workitemmodel.UpdateWorkItemInput{
			Revision: current.WorkItemRevision, ExpectedConfigRevision: &f.revision, Status: &status,
		})
		mustWI(t, err)
	}
	return r.ID
}

func TestBatchSprintMembershipOnPostgres(t *testing.T) {
	ctx := t.Context()
	f := newBatchUpdateFixture(t)
	active := f.sprint(t, "执行中", "active")
	planned := f.sprint(t, "计划")
	done := f.sprint(t, "已结束", "active", "done")
	story, bug := f.create(t, "story"), f.create(t, "bug")
	get := func(id string) workitemmodel.Record {
		t.Helper()
		r, err := f.WorkItems.Record(ctx, f.actor, f.project, id)
		mustWI(t, err)
		return r
	}
	item := func(id string) workitemmodel.RecordBatchUpdateItem {
		return workitemmodel.RecordBatchUpdateItem{ID: id, Revision: get(id).WorkItemRevision}
	}
	preview := func(input workitemmodel.RecordBatchUpdateInput) workitemmodel.RecordBatchUpdateInput {
		t.Helper()
		p, err := f.WorkItems.PreviewRecordBatchUpdate(ctx, f.actor, f.project, input)
		mustWI(t, err)
		if !p.CanApply {
			t.Fatalf("unexpected rejection: %+v", p.Items)
		}
		input.PreviewHash = p.PreviewHash
		return input
	}
	apply := func(in workitemmodel.RecordBatchUpdateInput) workitemmodel.WorkItemBatchResult {
		t.Helper()
		out, err := f.WorkItems.ApplyRecordBatchUpdate(ctx, f.actor, f.project, in)
		mustWI(t, err)
		for _, r := range out.Items {
			if get(r.ID).WorkItemRevision != r.Revision {
				t.Errorf("stale receipt for %s", r.ID)
			}
		}
		return out
	}
	in := workitemmodel.RecordBatchUpdateInput{ExpectedConfigRevision: f.revision, IdempotencyKey: "assign",
		Items: []workitemmodel.RecordBatchUpdateItem{item(story.ID), item(bug.ID)}, SprintID: workitemmodel.RecordBatchSprint{ID: active},
		Values:      map[string]workitemmodel.RecordBatchFieldChange{"labels": {Set: json.RawMessage(`["one","two"]`)}, "channels": {Add: []string{"web"}}, "reviewers": {Add: []string{"zhou"}}},
		AssigneeIDs: &workitemmodel.RecordBatchAssigneeChange{Add: []string{"zhou"}}}
	in = preview(in)
	if get(story.ID).SprintID != "" {
		t.Fatal("preview changed a link")
	}
	tampered := in
	tampered.SprintID = workitemmodel.RecordBatchSprint{Clear: true}
	_, err := f.WorkItems.ApplyRecordBatchUpdate(ctx, f.actor, f.project, tampered)
	requireWIErr(t, err, http.StatusConflict, "invalid_record_batch_preview")
	var result workitemmodel.WorkItemBatchResult
	statements, err := f.trace.Capture(func() error {
		var err error
		result, err = f.WorkItems.ApplyRecordBatchUpdate(ctx, f.actor, f.project, in)
		return err
	})
	mustWI(t, err)
	for _, fragment := range []string{"SELECT relation_id,source_id,target_id FROM record_links", "INSERT INTO record_links", "INSERT INTO sprint_scope_entries"} {
		n := 0
		for _, q := range statements {
			if strings.Contains(q.SQL, fragment) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("got %d statements containing %q, want one", n, fragment)
		}
	}
	if !reflect.DeepEqual(result, apply(in)) {
		t.Fatal("membership receipt changed on replay")
	}
	for _, id := range []string{story.ID, bug.ID} {
		if r := get(id); r.SprintID != active || !slices.Equal(r.AssigneeIDs, []string{"zhou"}) {
			t.Fatalf("missing assignment for %s", id)
		}
	}
	move, clear := item(story.ID), item(bug.ID)
	move.SprintID = workitemmodel.RecordBatchSprint{ID: planned}
	move.Values = map[string]workitemmodel.RecordBatchFieldChange{"labels": {Add: []string{"two", "three"}, Remove: []string{"one", "absent"}},
		"channels": {Add: []string{"mobile"}, Remove: []string{"web"}}, "reviewers": {Remove: []string{"zhou"}}}
	move.AssigneeIDs = &workitemmodel.RecordBatchAssigneeChange{Remove: []string{"zhou"}}
	clear.SprintID = workitemmodel.RecordBatchSprint{Clear: true}
	next := preview(workitemmodel.RecordBatchUpdateInput{ExpectedConfigRevision: f.revision, Items: []workitemmodel.RecordBatchUpdateItem{move, clear}, IdempotencyKey: "assign"})
	_, err = f.WorkItems.ApplyRecordBatchUpdate(ctx, f.actor, f.project, next)
	requireWIErr(t, err, http.StatusConflict, "idempotency_conflict")
	next.IdempotencyKey = "move"
	apply(next)
	if r := get(bug.ID); r.SprintID != "" || r.WorkItemRevision == clear.Revision {
		t.Fatal("a sprint-only clear must invalidate the visible revision")
	}
	current := get(story.ID)
	if current.SprintID != planned || len(current.AssigneeIDs) != 0 {
		t.Fatal("move or assignee removal lost")
	}
	for field, want := range map[string][]string{"labels": {"two", "three"}, "channels": {"mobile"}, "reviewers": {}} {
		var got []string
		mustWI(t, json.Unmarshal(current.Values[field], &got))
		if !slices.Equal(got, want) {
			t.Errorf("%s got %v, want %v", field, got, want)
		}
	}
	var closed, open int
	mustWI(t, f.DB().QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE removed_at IS NOT NULL AND NOT initial),count(*) FILTER (WHERE removed_at IS NULL)
		FROM sprint_scope_entries WHERE (tenant_id,project_id,sprint_id)=($1,$2,$3)`, f.actor.TenantID(), f.project, active).Scan(&closed, &open))
	if closed != 2 || open != 0 {
		t.Fatalf("scope closed=%d open=%d", closed, open)
	}
	for _, id := range []string{done, story.ID} {
		bad, err := f.WorkItems.PreviewRecordBatchUpdate(ctx, f.actor, f.project, workitemmodel.RecordBatchUpdateInput{
			ExpectedConfigRevision: f.revision, Items: []workitemmodel.RecordBatchUpdateItem{item(bug.ID)}, SprintID: workitemmodel.RecordBatchSprint{ID: id}})
		mustWI(t, err)
		if bad.CanApply || bad.Items[0].Code != "sprint_target_unavailable" || len(bad.Items[0].FieldErrors) != 1 || bad.Items[0].FieldErrors[0].Property != "sprint" {
			t.Fatalf("invalid destination: %+v", bad)
		}
	}
	// A different writer changes only the sprint between preview and apply.
	conflicting := preview(workitemmodel.RecordBatchUpdateInput{ExpectedConfigRevision: f.revision,
		Items: []workitemmodel.RecordBatchUpdateItem{item(story.ID), item(bug.ID)}, SprintID: workitemmodel.RecordBatchSprint{ID: active},
		Values: map[string]workitemmodel.RecordBatchFieldChange{"notes": {Set: json.RawMessage(`"must roll back"`)}}})
	_, err = f.WorkItems.CreateLink(ctx, f.actor, f.project, workitemmodel.CreateLinkInput{RelationID: "issues", SourceID: bug.ID, TargetID: planned})
	mustWI(t, err)
	_, err = f.WorkItems.ApplyRecordBatchUpdate(ctx, f.actor, f.project, conflicting)
	requireWIErr(t, err, http.StatusConflict, "stale_revision")
	if r := get(story.ID); r.WorkItemRevision != current.WorkItemRevision || r.SprintID != planned {
		t.Fatal("stale sibling caused a partial commit")
	}
	mustWI(t, f.WorkItems.DeleteLink(ctx, f.actor, f.project, workitemmodel.Link{RelationID: "issues", SourceID: bug.ID, TargetID: planned}))
	_, err = f.WorkItems.ApplyRecordBatchUpdate(ctx, f.actor, f.project, conflicting)
	requireWIErr(t, err, http.StatusConflict, "stale_revision")
}

func TestBatchSprintPermissionsAndCapacityOnPostgres(t *testing.T) {
	ctx := t.Context()
	f := newBatchUpdateFixture(t)
	sprint := f.sprint(t, "下一次")
	story := f.create(t, "story")
	subject, err := authz.NewMemberSubject(f.actor.TenantID(), "zhou")
	mustWI(t, err)
	editor := workitemmodel.Actor{Subject: subject}
	r, err := f.WorkItems.Record(ctx, editor, f.project, story.ID)
	mustWI(t, err)
	in := workitemmodel.RecordBatchUpdateInput{ExpectedConfigRevision: f.revision, SprintID: workitemmodel.RecordBatchSprint{ID: sprint},
		Items: []workitemmodel.RecordBatchUpdateItem{{ID: r.ID, Revision: r.WorkItemRevision}}}
	app, err := authz.NewInstallationSubject(f.actor.TenantID(), "app", "installation")
	mustWI(t, err)
	for _, change := range []workitemmodel.RecordBatchUpdateItem{
		{SprintID: in.SprintID}, {SprintID: workitemmodel.RecordBatchSprint{Clear: true}},
		{AssigneeIDs: &workitemmodel.RecordBatchAssigneeChange{Set: []string{}}},
		{AssigneeIDs: &workitemmodel.RecordBatchAssigneeChange{Add: []string{"zhou"}}},
	} {
		change.ID, change.Revision = story.ID, story.Revision
		_, err = f.WorkItems.PreviewRecordBatchUpdate(ctx, workitemmodel.Actor{Subject: app}, f.project, workitemmodel.RecordBatchUpdateInput{
			ExpectedConfigRevision: f.revision, Items: []workitemmodel.RecordBatchUpdateItem{change}})
		requireWIErr(t, err, http.StatusForbidden, "application_operation_forbidden")
	}
	p, err := f.WorkItems.PreviewRecordBatchUpdate(ctx, editor, f.project, in)
	mustWI(t, err)
	if p.CanApply || p.Items[0].Code != "record_link_capacity_forbidden" {
		t.Fatalf("missing singleton guard: %+v", p)
	}
	a, b := f.create(t, "bug"), f.create(t, "bug")
	in.Items = []workitemmodel.RecordBatchUpdateItem{{ID: a.ID, Revision: a.Revision}, {ID: b.ID, Revision: b.Revision}}
	p, err = f.WorkItems.PreviewRecordBatchUpdate(ctx, f.actor, f.project, in)
	mustWI(t, err)
	if p.CanApply || p.Items[1].Code != "relation_limit" {
		t.Fatalf("aggregate limit was ignored: %+v", p)
	}
	job, err := f.WorkItems.CreateRecordBatch(ctx, f.actor, f.project, workitemmodel.RecordBatchInput{
		Action: workitemmodel.RecordBatchUpdate, ExpectedConfigRevision: f.revision, Items: []workitemmodel.WorkItemBatchItem{a, b},
		RecordBatchChanges: workitemmodel.RecordBatchChanges{SprintID: in.SprintID}})
	mustWI(t, err)
	_, err = f.WorkItems.RunNextRecordBatch(ctx)
	mustWI(t, err)
	status, err := f.WorkItems.RecordBatch(ctx, f.actor, f.project, job.ID)
	mustWI(t, err)
	if status.ChangedItems != 1 || status.RejectedItems != 1 {
		t.Fatalf("worker must consume one free slot: %+v", status)
	}
	other := f.sprint(t, "交换迭代")
	first, second := a.ID, b.ID
	get := func(id string) workitemmodel.Record {
		t.Helper()
		r, err := f.WorkItems.Record(ctx, editor, f.project, id)
		mustWI(t, err)
		return r
	}
	if get(first).SprintID == "" {
		first, second = second, first
	}
	_, err = f.WorkItems.CreateLink(ctx, f.actor, f.project, workitemmodel.CreateLinkInput{RelationID: "issues", SourceID: second, TargetID: other})
	mustWI(t, err)
	swap := workitemmodel.RecordBatchUpdateInput{ExpectedConfigRevision: f.revision, IdempotencyKey: "swap",
		Items: []workitemmodel.RecordBatchUpdateItem{
			{ID: first, Revision: get(first).WorkItemRevision, SprintID: workitemmodel.RecordBatchSprint{ID: other}},
			{ID: second, Revision: get(second).WorkItemRevision, SprintID: workitemmodel.RecordBatchSprint{ID: sprint}}}}
	p, err = f.WorkItems.PreviewRecordBatchUpdate(ctx, editor, f.project, swap)
	mustWI(t, err)
	if !p.CanApply {
		t.Fatalf("both singleton slots are released: %+v", p)
	}
	swap.PreviewHash = p.PreviewHash
	for range 2 {
		_, err = f.WorkItems.ApplyRecordBatchUpdate(ctx, editor, f.project, swap)
		mustWI(t, err)
	}
	if get(first).SprintID != other || get(second).SprintID != sprint {
		t.Fatal("bounded swap did not preserve both memberships")
	}
}

func TestBatchActiveSprintLimitOnPostgres(t *testing.T) {
	ctx := t.Context()
	f := newBatchUpdateFixture(t)
	sprint := f.sprint(t, "边界")
	leaving := f.create(t, "story")
	entering := f.create(t, "bug")
	another := f.create(t, "story")
	// Populate 999 ordinary members of the sprint before it starts.
	execWI(t, f.DB(), `WITH created AS (
		INSERT INTO records(tenant_id,project_id,id,type_id,title,status,attributes,config_revision,flow_key,created_by_member_id)
		SELECT r.tenant_id,r.project_id,('019232bc-0080-7000-8002-' || lpad(to_hex(n),12,'0'))::uuid,r.type_id,r.title,r.status,
			r.attributes,r.config_revision,r.flow_key,r.created_by_member_id
		FROM records r CROSS JOIN generate_series(1,$4::int) AS generated(n) WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		RETURNING tenant_id,project_id,id,type_id
	) INSERT INTO record_links (tenant_id,project_id,relation_id,source_type_id,target_type_id,source_id,target_id)
		SELECT tenant_id,project_id,'stories','iteration',type_id,$5::uuid,id FROM created`,
		f.actor.TenantID(), f.project, leaving.ID, workitemmodel.MaxSprintScopeItems-1, sprint)
	read := func(id string) workitemmodel.Record {
		t.Helper()
		r, err := f.WorkItems.Record(ctx, f.actor, f.project, id)
		mustWI(t, err)
		return r
	}
	active := "active"
	_, err := f.WorkItems.UpdateWorkItem(ctx, f.actor, f.project, sprint, workitemmodel.UpdateWorkItemInput{
		Revision: read(sprint).WorkItemRevision, ExpectedConfigRevision: &f.revision, Status: &active})
	mustWI(t, err)
	add := func(i workitemmodel.WorkItemBatchItem) workitemmodel.RecordBatchUpdateItem {
		return workitemmodel.RecordBatchUpdateItem{ID: i.ID, Revision: i.Revision, SprintID: workitemmodel.RecordBatchSprint{ID: sprint}}
	}
	request := workitemmodel.RecordBatchUpdateInput{ExpectedConfigRevision: f.revision, Items: []workitemmodel.RecordBatchUpdateItem{add(entering), add(another)}}
	preview, err := f.WorkItems.PreviewRecordBatchUpdate(ctx, f.actor, f.project, request)
	mustWI(t, err)
	if preview.CanApply || preview.Items[1].Code != "sprint_too_large" {
		t.Fatalf("combined occupancy: %+v", preview)
	}
	request.Items = request.Items[:1]
	preview, err = f.WorkItems.PreviewRecordBatchUpdate(ctx, f.actor, f.project, request)
	mustWI(t, err)
	if !preview.CanApply {
		t.Fatalf("last slot unavailable: %+v", preview)
	}
	request.PreviewHash = preview.PreviewHash
	_, err = f.WorkItems.CreateLink(ctx, f.actor, f.project, workitemmodel.CreateLinkInput{RelationID: "stories", SourceID: sprint, TargetID: leaving.ID})
	mustWI(t, err)
	_, err = f.WorkItems.ApplyRecordBatchUpdate(ctx, f.actor, f.project, request)
	requireWIErr(t, err, http.StatusConflict, "sprint_too_large")
	request.Items = append(request.Items, workitemmodel.RecordBatchUpdateItem{ID: leaving.ID, Revision: read(leaving.ID).WorkItemRevision, SprintID: workitemmodel.RecordBatchSprint{Clear: true}})
	request.PreviewHash = ""
	preview, err = f.WorkItems.PreviewRecordBatchUpdate(ctx, f.actor, f.project, request)
	mustWI(t, err)
	if !preview.CanApply {
		t.Fatalf("release must count before admission: %+v", preview)
	}
	request.PreviewHash = preview.PreviewHash
	_, err = f.WorkItems.ApplyRecordBatchUpdate(ctx, f.actor, f.project, request)
	mustWI(t, err)
	var n, linked, unlinked int
	mustWI(t, f.DB().QueryRowContext(ctx, `SELECT count(*) FROM sprint_scope_entries
		WHERE (tenant_id,project_id,sprint_id)=($1,$2,$3) AND removed_at IS NULL`, f.actor.TenantID(), f.project, sprint).Scan(&n))
	mustWI(t, f.DB().QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE event_type='work_item.linked'),count(*) FILTER(WHERE event_type='work_item.unlinked')
		FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)`, f.actor.TenantID(), f.project).Scan(&linked, &unlinked))
	if n != workitemmodel.MaxSprintScopeItems || linked != 2 || unlinked != 1 || read(leaving.ID).SprintID != "" || read(entering.ID).SprintID != sprint {
		t.Fatalf("scope=%d links=%d removals=%d", n, linked, unlinked)
	}
}
