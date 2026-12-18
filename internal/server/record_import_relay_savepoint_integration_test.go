package server_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	providers "github.com/AsterLabsHQ/aster-server/internal/data"
	workitemproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordImportDiscardsStagedEventWithFailedRowOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "导入事件保存点")
	must(t, err)
	release, err := projectfixture.PublishTemplate(ctx, world.Definition, definitionActorForAPITest(t, admin), space.ID, projectfixture.SampleDefinition())
	must(t, err)
	project, err := world.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "导入事件保存点", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision,
	})
	must(t, err)

	const rejectedTitle = "已暂存事件后拒绝"
	var rejectedEventID string
	var rejectedOutboxPosition int64
	hooks := world.CrossSpace.Hooks()
	original := hooks.OnProjectEvent
	hooks.OnProjectEvent = func(ctx context.Context, tx *sql.Tx, event crossspacemodel.Event, snapshot json.RawMessage, changes []crossspacemodel.EventFieldChange) error {
		if err := original(ctx, tx, event, snapshot, changes); err != nil {
			return err
		}
		if event.Type != "work_item.created" {
			return nil
		}
		var title string
		if err := tx.QueryRowContext(ctx, `SELECT title FROM records WHERE (tenant_id, project_id, id) = ($1,$2,$3)`,
			event.TenantID, event.ProjectID, event.Resource.ID).Scan(&title); err != nil {
			return err
		}
		if title != rejectedTitle {
			return nil
		}
		if err := tx.QueryRowContext(ctx, `SELECT position FROM event_outbox WHERE event_id = $1`,
			event.EventID).Scan(&rejectedOutboxPosition); err != nil {
			return err
		}
		rejectedEventID = event.EventID
		return errs.Conflict("test_import_row_rejected", "测试在工作项事件暂存后拒绝导入行")
	}
	manager := platformdb.NewTxManager(db)
	importer := workitemproviders.NewImportExportService(manager, providers.NewWorkItemService(manager, hooks), hooks)
	actor := importexportbiz.Actor{Subject: identityTestSubject(t, admin), RequestID: admin.RequestID}
	session, err := importer.CreateRecordImport(ctx, actor, project.ID, importexportbiz.CreateRecordImportInput{
		TypeID: "bug", FileName: "relay.csv",
		Content: strings.NewReader("__title\n正常第一行\n" + rejectedTitle + "\n正常第三行\n"),
	})
	must(t, err)
	preview, err := importer.PreviewRecordImport(ctx, actor, project.ID, session.ID)
	must(t, err)
	if preview.CreatableRows != 3 {
		t.Fatalf("expected three creatable rows at preview, got %+v", preview)
	}
	_, err = importer.ApplyRecordImport(ctx, actor, project.ID, session.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash: preview.PreviewHash, IdempotencyKey: "apply-relay-savepoint",
	})
	must(t, err)
	var before int64
	must(t, db.QueryRowContext(ctx, `SELECT COALESCE(max(last_sequence), 0) FROM event_relay_streams
		WHERE (tenant_id, scope_kind, scope_id) = ($1, 'project', $2)`, admin.TenantID, project.ID).Scan(&before))
	for range 5 {
		worked, err := importer.RunNextRecordImport(ctx)
		must(t, err)
		if !worked {
			break
		}
	}
	done, err := importer.RecordImport(ctx, actor, project.ID, session.ID)
	must(t, err)
	if done.CreatedRows != 2 || done.FailedRows != 1 || rejectedEventID == "" || rejectedOutboxPosition <= 0 {
		t.Fatalf("expected two commits and one failure after staging, got %+v, staged=%s/%d", done, rejectedEventID, rejectedOutboxPosition)
	}

	var clean, contiguous bool
	var created, completed int
	must(t, db.QueryRowContext(ctx, `SELECT
		NOT EXISTS (SELECT 1 FROM event_outbox WHERE event_id = $4 OR position = $5)
			AND NOT EXISTS (SELECT 1 FROM audit_events WHERE id = $4)
			AND NOT EXISTS (SELECT 1 FROM event_relay_queue WHERE scope_kind = 'project' AND event_id = $4),
		min(stream_sequence) = $3 + 1 AND max(stream_sequence) = $3 + count(*),
		count(*) FILTER (WHERE event_type = 'work_item.created'),
		count(*) FILTER (WHERE event_type = 'work_item.import_completed')
		FROM event_relay_queue
		WHERE (tenant_id, scope_kind, scope_id) = ($1, 'project', $2) AND stream_sequence > $3`,
		admin.TenantID, project.ID, before, rejectedEventID, rejectedOutboxPosition).Scan(&clean, &contiguous, &created, &completed))
	if !clean || !contiguous || created != 2 || completed != 1 {
		t.Fatalf("unexpected import relay outcome: rollback=%t contiguous=%t created=%d completed=%d", clean, contiguous, created, completed)
	}
}
