package workitem_test

import (
	"encoding/json"
	"strings"
	"testing"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestRecordBatchGroupProjectsOnlyAcceptedItemsOnPostgres(t *testing.T) {
	ctx := t.Context()
	f := newBatchUpdateFixture(t)
	items := []workitemmodel.WorkItemBatchItem{f.create(t, "story"), f.create(t, "story"), f.create(t, "bug")}
	items[1].Revision = workitemmodel.WorkItemRevision(strings.Repeat("0", 64))
	rejected := []string{items[1].ID}
	before := f.snapshot(t, rejected)
	job, err := f.WorkItems.CreateRecordBatch(ctx, f.actor, f.project, workitemmodel.RecordBatchInput{
		Action: workitemmodel.RecordBatchUpdate, ExpectedConfigRevision: f.revision, Items: items,
		RecordBatchChanges: workitemmodel.RecordBatchChanges{Values: map[string]json.RawMessage{
			"notes": json.RawMessage(`"新备注"`), "launch": json.RawMessage(`"2030-02-03"`),
		}},
	})
	mustWI(t, err)
	statements, err := f.trace.Capture(func() error {
		_, err := f.WorkItems.RunNextRecordBatch(ctx)
		return err
	})
	mustWI(t, err)
	done, err := f.WorkItems.RecordBatch(ctx, f.actor, f.project, job.ID)
	mustWI(t, err)
	if done.Status != workitemmodel.RecordBatchCompleted || done.ChangedItems != 2 || done.RejectedItems != 1 || f.snapshot(t, rejected) != before {
		t.Fatalf("unexpected partial update: %+v", done)
	}
	var dates, texts int
	for _, statement := range statements {
		if strings.Contains(statement.SQL, "INSERT INTO automation_record_date_values") {
			dates++
		}
		if strings.Contains(statement.SQL, "INSERT INTO search_documents") {
			texts++
		}
	}
	if dates != 1 || texts != 1 {
		t.Fatalf("one group ran %d date inserts and %d search writes", dates, texts)
	}
	var projected int
	mustWI(t, f.DB().QueryRowContext(ctx, `SELECT count(*) FROM automation_record_date_values d
		JOIN search_documents s ON (s.tenant_id,s.project_id,s.object_id)=(d.tenant_id,d.project_id,d.record_id::text)
		WHERE (d.tenant_id,d.project_id,d.field_id,d.value_date)=($1,$2,'launch','2030-02-03')
		  AND (s.object_kind,s.fragment_kind,s.fragment_id,s.content)=('work_item','description','notes','新备注')`,
		f.actor.TenantID(), f.project).Scan(&projected))
	if projected != 2 {
		t.Fatalf("the group committed %d matching dates and search texts, want 2", projected)
	}
}
