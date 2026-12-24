package server_test

import (
	"database/sql"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

type recordBatchWorld struct {
	*projectfixture.World
	db            *sql.DB
	project       string
	revision      int64
	owner, editor testworld.Actor
}

func newRecordBatchWorld(t *testing.T) recordBatchWorld {
	t.Helper()
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	w := recordBatchWorld{World: projectfixture.New(db), db: db,
		owner:  testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID},
		editor: testworld.Actor{TenantID: schema.DemoTenantID, MemberID: "zhou"}}
	project, err := createAPITestProjectInOwnSpace(t, w.World, w.owner, configmodel.CreateProjectInput{Name: "后台批量修改", TemplateID: "software"})
	must(t, err)
	w.project = project.ID
	_, err = w.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, w.owner), project.ID, w.editor.MemberID, "editor")
	must(t, err)
	must(t, w.BootstrapTenantAdmin(ctx, w.owner.TenantID, w.owner.MemberID))
	config, err := w.Definition.Config(ctx, definitionActorForAPITest(t, w.owner), project.ID)
	must(t, err)
	w.revision = config.Revision
	return w
}

func (w recordBatchWorld) items(t *testing.T, reader testworld.Actor, count int) []workitemmodel.WorkItemBatchItem {
	t.Helper()
	items := make([]workitemmodel.WorkItemBatchItem, 0, count)
	for range count {
		record, err := createAPITestRecord(t, w.WorkItems, t.Context(), w.owner, w.project, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "批量目标"}, "")
		must(t, err)
		items = append(items, w.item(t, reader, record.ID))
	}
	return items
}

// item reads the revision as the member who submits it, because it depends on
// what the reader can see.
func (w recordBatchWorld) item(t *testing.T, reader testworld.Actor, id string) workitemmodel.WorkItemBatchItem {
	t.Helper()
	return workitemmodel.WorkItemBatchItem{ID: id, Revision: lifecycleFixtureRevision(t, w.World, reader, w.project, id)}
}

func (w recordBatchWorld) create(t *testing.T, actor testworld.Actor, input workitembiz.RecordBatchInput) (workitembiz.RecordBatch, error) {
	t.Helper()
	input.ExpectedConfigRevision = w.revision
	return w.WorkItems.CreateRecordBatch(t.Context(), workItemActorForAPITest(t, actor), w.project, input)
}

func (w recordBatchWorld) start(t *testing.T, actor testworld.Actor, input workitembiz.RecordBatchInput) workitembiz.RecordBatch {
	t.Helper()
	batch, err := w.create(t, actor, input)
	must(t, err)
	if batch.Status != workitemmodel.RecordBatchQueued || batch.TotalItems != len(input.Items) || batch.ChangedItems+batch.RejectedItems != 0 ||
		batch.FinishedAt != nil || batch.ExpiresAt.Sub(batch.CreatedAt) != 24*time.Hour {
		t.Fatalf("unexpected new batch: %+v", batch)
	}
	return batch
}

func (w recordBatchWorld) run(t *testing.T) {
	t.Helper()
	if worked, err := w.WorkItems.RunNextRecordBatch(t.Context()); err != nil || !worked {
		t.Fatalf("no batch ran: %v", err)
	}
}

func (w recordBatchWorld) get(t *testing.T, actor testworld.Actor, id string) (workitembiz.RecordBatch, map[string]string) {
	t.Helper()
	batch, err := w.WorkItems.RecordBatch(t.Context(), workItemActorForAPITest(t, actor), w.project, id)
	must(t, err)
	list, err := w.WorkItems.RecordBatchRejections(t.Context(), workItemActorForAPITest(t, actor), w.project, id)
	must(t, err)
	codes := make(map[string]string, len(list.Items))
	for _, item := range list.Items {
		if item.Message == "" {
			t.Errorf("rejection without a message: %+v", item)
		}
		codes[item.ID] = item.Code
	}
	if len(codes) != batch.RejectedItems {
		t.Fatalf("batch counts %d rejections and lists %v", batch.RejectedItems, codes)
	}
	return batch, codes
}

func (w recordBatchWorld) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	must(t, w.db.QueryRowContext(t.Context(), query, args...).Scan(&count))
	return count
}

func (w recordBatchWorld) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	_, err := w.db.ExecContext(t.Context(), statement, args...)
	must(t, err)
}

const batchDueDate = "2027-01-29"

func (w recordBatchWorld) due(t *testing.T) int {
	t.Helper()
	return w.count(t, `SELECT count(*) FROM records WHERE project_id=$1 AND planned_due_date=$2::date`, w.project, batchDueDate)
}

func TestRecordBatchChangesEveryItemItCanOnPostgres(t *testing.T) {
	w := newRecordBatchWorld(t)
	items := w.items(t, w.editor, 107)
	edited, gone, title := items[3], items[60], "刚刚改过"
	_, err := w.WorkItems.UpdateWorkItem(t.Context(), workItemActorForAPITest(t, w.editor), w.project, edited.ID,
		workitembiz.UpdateWorkItemInput{Revision: edited.Revision, Title: &title})
	must(t, err)
	must(t, w.WorkItems.DeleteRecord(t.Context(), workItemActorForAPITest(t, w.owner), w.project, gone.ID, w.item(t, w.owner, gone.ID).Revision))

	input := workitembiz.RecordBatchInput{Action: workitembiz.RecordBatchUpdate, Items: items,
		RecordBatchChanges: workitembiz.RecordBatchChanges{Schedule: &workitemmodel.Schedule{DueDate: batchDueDate}}}
	batch := w.start(t, w.editor, input)
	w.run(t)
	done, codes := w.get(t, w.editor, batch.ID)
	if done.Status != workitemmodel.RecordBatchCompleted || done.FinishedAt == nil || done.ChangedItems != 105 ||
		len(codes) != 2 || codes[edited.ID] != "stale_revision" || codes[gone.ID] != "record_not_found" {
		t.Fatalf("unexpected result: %+v %v", done, codes)
	}
	if due := w.due(t); due != 105 {
		t.Fatalf("%d items have the new date", due)
	}
	if events := w.count(t, `SELECT count(*) FROM audit_events WHERE project_id=$1 AND actor_member_id=$2 AND request_id=$3
		AND event_type='work_item.schedule_changed'`, w.project, w.editor.MemberID, batch.ID); events != 105 {
		t.Fatalf("%d changes are audited for the member and the batch", events)
	}
	if leases := w.count(t, `SELECT count(*) FROM background_job_leases WHERE queue_kind='record_batch'`); leases != 0 {
		t.Fatalf("%d leases are left", leases)
	}

	// The same request again changes nothing.
	again := w.start(t, w.editor, input)
	w.run(t)
	if repeated, _ := w.get(t, w.editor, again.ID); repeated.ChangedItems != 0 || repeated.RejectedItems != 107 || repeated.Status != workitemmodel.RecordBatchCompleted {
		t.Fatalf("a repeated batch changed items: %+v", repeated)
	}
	if worked, err := w.WorkItems.RunNextRecordBatch(t.Context()); worked || err != nil {
		t.Fatalf("a finished batch ran again: %v", err)
	}

	moved := w.start(t, w.editor, workitembiz.RecordBatchInput{Action: workitembiz.RecordBatchTransition, Items: []workitemmodel.WorkItemBatchItem{w.item(t, w.editor, items[0].ID)},
		RecordBatchChanges: workitembiz.RecordBatchChanges{Status: "no-such-status"}})
	w.run(t)
	if result, codes := w.get(t, w.editor, moved.ID); result.Status != workitemmodel.RecordBatchCompleted || codes[items[0].ID] == "" {
		t.Fatalf("an impossible transition was not rejected: %+v %v", result, codes)
	}
}

func TestRecordBatchRemovesDependentItemsFirstOnPostgres(t *testing.T) {
	w := newRecordBatchWorld(t)
	family := func() []workitemmodel.WorkItemBatchItem {
		parent, err := createAPITestRecord(t, w.WorkItems, t.Context(), w.owner, w.project, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "母工作项"}, "")
		must(t, err)
		pack, err := w.Planning.ApplyTaskTemplate(t.Context(), planningActorForAPITest(t, w.owner), w.project, parent.ID, "requirement_delivery", planningbiz.ApplyTaskTemplateInput{})
		must(t, err)
		return []workitemmodel.WorkItemBatchItem{w.item(t, w.owner, parent.ID), w.item(t, w.owner, pack.Items[0].ID), w.item(t, w.owner, pack.Items[1].ID)}
	}
	// The parent and its subtasks are submitted in the wrong order and end up
	// in different groups.
	whole, blocked := family(), family()
	items := append(slices.Clone(whole), blocked[0])
	items = append(items, w.items(t, w.owner, 52)...)
	items = append(items, blocked[2])
	for _, action := range []string{workitembiz.RecordBatchArchive, workitembiz.RecordBatchDelete} {
		if action == workitembiz.RecordBatchDelete {
			whole, blocked = family(), family()
			items = append(slices.Clone(whole), blocked[0], blocked[2])
		}
		batch := w.start(t, w.owner, workitembiz.RecordBatchInput{Action: action, Items: items})
		w.run(t)
		done, codes := w.get(t, w.owner, batch.ID)
		if done.Status != workitemmodel.RecordBatchCompleted || done.ChangedItems != len(items)-1 || len(codes) != 1 || codes[blocked[0].ID] == "" {
			t.Fatalf("%s: unexpected result: %+v %v", action, done, codes)
		}
		ids := make([]string, len(items))
		for i, item := range items {
			ids[i] = item.ID
		}
		if removed := w.count(t, `SELECT count(*) FROM records WHERE project_id=$1 AND id=ANY($2::uuid[])
			AND CASE WHEN $3='delete' THEN deleted_at ELSE archived_at END IS NOT NULL`, w.project, ids, action); removed != len(items)-1 {
			t.Fatalf("%s: %d items are gone", action, removed)
		}
	}
}

func TestRecordBatchBelongsToItsMemberOnPostgres(t *testing.T) {
	w := newRecordBatchWorld(t)
	items := w.items(t, w.editor, 2)
	input := workitembiz.RecordBatchInput{Action: workitembiz.RecordBatchUpdate, Items: items,
		RecordBatchChanges: workitembiz.RecordBatchChanges{Schedule: &workitemmodel.Schedule{DueDate: batchDueDate}}}
	viewer := testworld.Actor{TenantID: w.owner.TenantID, MemberID: "lin"}
	_, err := w.create(t, viewer, input)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = w.Definition.SetProjectMember(t.Context(), definitionActorForAPITest(t, w.owner), w.project, viewer.MemberID, "viewer")
	must(t, err)
	_, err = w.create(t, viewer, input)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")

	for name, wrong := range map[string]workitembiz.RecordBatchInput{
		"no change":          {Action: workitembiz.RecordBatchUpdate, Items: items},
		"unknown action":     {Action: "restore", Items: items},
		"no item":            {Action: workitembiz.RecordBatchArchive},
		"repeated item":      {Action: workitembiz.RecordBatchArchive, Items: []workitemmodel.WorkItemBatchItem{items[0], items[0]}},
		"changes to archive": {Action: workitembiz.RecordBatchArchive, Items: items, RecordBatchChanges: input.RecordBatchChanges},
		"no status":          {Action: workitembiz.RecordBatchTransition, Items: items},
		"update with status": {Action: workitembiz.RecordBatchUpdate, Items: items, RecordBatchChanges: workitembiz.RecordBatchChanges{AssigneeIDs: []string{}, Status: "done"}},
	} {
		if _, err := w.create(t, w.editor, wrong); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	stale := w
	stale.revision++
	_, err = stale.create(t, w.editor, input)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")

	first := w.start(t, w.editor, input)
	second, third := w.start(t, w.editor, input), w.start(t, w.editor, input)
	_, err = w.create(t, w.editor, input)
	requireDomainError(t, err, http.StatusConflict, "record_batch_busy")
	_, err = w.WorkItems.RecordBatch(t.Context(), workItemActorForAPITest(t, w.owner), w.project, first.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_batch_not_found")
	_, err = w.WorkItems.CancelRecordBatch(t.Context(), workItemActorForAPITest(t, w.owner), w.project, first.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_batch_not_found")
	list, err := w.WorkItems.RecordBatches(t.Context(), workItemActorForAPITest(t, w.editor), w.project)
	must(t, err)
	if len(list.Items) != 3 || list.Items[0].ID != third.ID || list.Items[2].ID != first.ID {
		t.Fatalf("unexpected list: %+v", list)
	}
	if list, err = w.WorkItems.RecordBatches(t.Context(), workItemActorForAPITest(t, w.owner), w.project); err != nil || len(list.Items) != 0 {
		t.Fatalf("batches of another member are listed: %+v %v", list, err)
	}

	for range 2 {
		canceled, err := w.WorkItems.CancelRecordBatch(t.Context(), workItemActorForAPITest(t, w.editor), w.project, first.ID)
		must(t, err)
		if canceled.Status != workitemmodel.RecordBatchCanceled || canceled.FinishedAt == nil {
			t.Fatalf("batch was not canceled: %+v", canceled)
		}
	}
	// A member who lost access changes nothing more, and the batch says why.
	w.exec(t, `DELETE FROM project_members WHERE project_id=$1 AND member_id=$2`, w.project, w.editor.MemberID)
	w.run(t)
	w.exec(t, `UPDATE record_batches SET expires_at=created_at+interval '1 microsecond' WHERE id=$1::uuid`, third.ID)
	if worked, err := w.WorkItems.RunNextRecordBatch(t.Context()); worked || err != nil {
		t.Fatalf("an expired batch ran: %v", err)
	}
	if due := w.due(t); due != 0 {
		t.Fatalf("%d items changed", due)
	}
	if failed := w.count(t, `SELECT count(*) FROM record_batches WHERE id=$1::uuid AND status='failed' AND error_code='project_not_found'`, second.ID); failed != 1 {
		t.Fatal("the batch of a removed member did not fail")
	}
	removed, err := w.WorkItems.CleanupExpiredRecordBatches(t.Context())
	must(t, err)
	if left := w.count(t, `SELECT count(*) FROM record_batches`); removed != 1 || left != 2 {
		t.Fatalf("cleanup removed %d batches and left %d", removed, left)
	}
}

func TestRecordBatchKeepsItsProgressAfterFailuresOnPostgres(t *testing.T) {
	w := newRecordBatchWorld(t)
	items := w.items(t, w.editor, 60)
	batch := w.start(t, w.editor, workitembiz.RecordBatchInput{Action: workitembiz.RecordBatchUpdate, Items: items,
		RecordBatchChanges: workitembiz.RecordBatchChanges{Schedule: &workitemmodel.Schedule{DueDate: batchDueDate}}})
	// The database refuses one item of the second group.
	w.exec(t, `CREATE FUNCTION refuse_batch_item() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'broken'; END $$`)
	w.exec(t, `CREATE TRIGGER refuse_batch_item BEFORE UPDATE ON records FOR EACH ROW WHEN (NEW.id='`+items[55].ID+`'::uuid) EXECUTE FUNCTION refuse_batch_item()`)
	attempts := 0
	for ; attempts < 10; attempts++ {
		w.exec(t, `UPDATE background_job_leases SET available_at=now() WHERE queue_kind='record_batch'`)
		worked, err := w.WorkItems.RunNextRecordBatch(t.Context())
		if !worked && err == nil {
			break
		}
		if due := w.due(t); due != 50 {
			t.Fatalf("attempt %d left %d changed items", attempts, due)
		}
		if running := w.count(t, `SELECT count(*) FROM record_batches WHERE status='running'`); running != 0 {
			t.Fatalf("attempt %d holds a place while the batch waits", attempts)
		}
	}
	failed, codes := w.get(t, w.editor, batch.ID)
	if failed.Status != workitemmodel.RecordBatchFailed || failed.ErrorCode != "record_batch_failed" || failed.ChangedItems != 50 || len(codes) != 0 || attempts > 4 {
		t.Fatalf("unexpected result after %d attempts: %+v %v", attempts, failed, codes)
	}
}

func TestRecordBatchCancelRollsTheCurrentGroupBackOnPostgres(t *testing.T) {
	w := newRecordBatchWorld(t)
	items := w.items(t, w.editor, 60)
	batch := w.start(t, w.editor, workitembiz.RecordBatchInput{Action: workitembiz.RecordBatchUpdate, Items: items,
		RecordBatchChanges: workitembiz.RecordBatchChanges{Schedule: &workitemmodel.Schedule{DueDate: batchDueDate}}})
	// The second group waits in the middle of its changes.
	w.exec(t, `CREATE FUNCTION hold_batch_item() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock(74123); RETURN NEW; END $$`)
	w.exec(t, `CREATE TRIGGER hold_batch_item BEFORE UPDATE ON records FOR EACH ROW WHEN (NEW.id='`+items[55].ID+`'::uuid) EXECUTE FUNCTION hold_batch_item()`)
	hold, err := w.db.BeginTx(t.Context(), nil)
	must(t, err)
	defer func() { _ = hold.Rollback() }()
	_, err = hold.ExecContext(t.Context(), `SELECT pg_advisory_xact_lock(74123)`)
	must(t, err)
	ran := make(chan error, 1)
	go func() {
		_, err := w.WorkItems.RunNextRecordBatch(t.Context())
		ran <- err
	}()
	for deadline := time.Now().Add(30 * time.Second); w.count(t, `SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND objid=74123 AND NOT granted`) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the second group did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	canceled, err := w.WorkItems.CancelRecordBatch(t.Context(), workItemActorForAPITest(t, w.editor), w.project, batch.ID)
	must(t, err)
	must(t, hold.Rollback())
	must(t, <-ran)
	after, _ := w.get(t, w.editor, batch.ID)
	if due := w.due(t); canceled.Status != workitemmodel.RecordBatchCanceled || canceled.ChangedItems != 50 || after.Status != canceled.Status || after.ChangedItems != 50 || due != 50 {
		t.Fatalf("%d items changed: %+v, later %+v", due, canceled, after)
	}
}
