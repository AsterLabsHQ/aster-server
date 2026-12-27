package importexport_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	filestorebiz "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/datafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

// exportFiles keeps the objects in memory. put runs before an object is stored.
type exportFiles struct {
	objects map[string][]byte
	put     func(context.Context) error
}

func (files *exportFiles) PutDerived(ctx context.Context, key string, body io.Reader, size int64, digest string) error {
	if files.put != nil {
		if err := files.put(ctx); err != nil {
			return err
		}
	}
	content, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(content)
	if int64(len(content)) != size || hex.EncodeToString(sum[:]) != digest || files.objects[key] != nil {
		return filestorebiz.ErrIntegrityMismatch
	}
	files.objects[key] = content
	return nil
}

func (files *exportFiles) SignDerived(_ context.Context, key, contentType string) (filestorebiz.SignedRequest, error) {
	if files.objects[key] == nil || contentType == "" {
		return filestorebiz.SignedRequest{}, errors.New("no such object")
	}
	return filestorebiz.SignedRequest{URL: "https://files.example.test/" + key, ExpiresAt: time.Now().Add(time.Minute)}, nil
}

func (files *exportFiles) DeleteDerived(_ context.Context, prefix string) error {
	for key := range files.objects {
		if strings.HasPrefix(key, prefix) {
			delete(files.objects, key)
		}
	}
	return nil
}

type exportWorld struct {
	*projectfixture.World
	db            *sql.DB
	files         *exportFiles
	exports       *importexport.Exports
	project       string
	admin, editor testworld.Actor
	secretGroup   identityfixture.TenantPermissionGroup
	// The editor sees the bugs and only their own requirement.
	bug, own, hidden string
}

func newExportWorld(t *testing.T) exportWorld {
	t.Helper()
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	w := exportWorld{
		World: projectfixture.New(db), db: db, files: &exportFiles{objects: map[string][]byte{}},
		admin:  testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID},
		editor: testworld.Actor{TenantID: schema.DemoTenantID, MemberID: "zhou"},
	}
	w.exports = datafixture.NewExportService(platformdb.NewTxManager(db), w.files)
	must(t, w.BootstrapTenantAdmin(ctx, w.admin.TenantID, w.admin.MemberID))
	group, err := w.Identity.CreateTenantPermissionGroup(ctx, testSubject(w.admin), "", identityfixture.CreateTenantPermissionGroupInput{
		Name: "机密", MemberIDs: []string{w.admin.MemberID, w.editor.MemberID},
	})
	must(t, err)
	w.secretGroup = group

	owner := definitionActorForTest(w.admin)
	space, err := w.Definition.CreateSpace(ctx, owner, "后台导出")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Fields = append(draft.Fields, configmodel.ProjectField{ID: "secret", Key: "secret", Name: "机密列", Kind: "text"})
	draft.Fields = append(draft.Fields, configmodel.ProjectField{ID: "salary", Key: "salary", Name: "机密数字", Kind: "number"},
		configmodel.ProjectField{ID: "doubled", Key: "doubled", Name: "由机密数字计算", Kind: "formula", Formula: &configmodel.FormulaDefinition{
			ResultKind: "number", Expression: configmodel.FormulaExpression{Op: "add", Args: []configmodel.FormulaExpression{
				{Op: "field", FieldID: "salary"}, {Op: "field", FieldID: "salary"}}}}})
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "secret", ReadGroupIDs: []string{group.ID}, WriteGroupIDs: []string{group.ID}},
		configmodel.ProjectFieldBinding{FieldID: "salary", ReadGroupIDs: []string{group.ID}, WriteGroupIDs: []string{group.ID}},
		configmodel.ProjectFieldBinding{FieldID: "doubled"})
	draft.Types[1].Visibility = "participants"
	release, err := projectfixture.PublishTemplate(ctx, w.Definition, owner, space.ID, draft)
	must(t, err)
	project, err := w.Definition.CreateProject(ctx, owner, configmodel.CreateProjectInput{
		Name: "后台导出", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision,
	})
	must(t, err)
	w.project = project.ID
	_, err = w.Definition.SetProjectMember(ctx, owner, project.ID, w.editor.MemberID, "editor")
	must(t, err)
	create := func(input workitemmodel.CreateWorkItemInput) string {
		record, err := w.WorkItems.CreateWorkItem(ctx, workItemActor(w.admin), project.ID, input, "")
		must(t, err)
		return record.ID
	}
	w.bug = create(workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "缺陷", Values: map[string]json.RawMessage{
		"secret": json.RawMessage(`"绝密"`), "salary": json.RawMessage(`4321`)}})
	w.own = create(workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "自己的需求", AssigneeIDs: []string{w.editor.MemberID}})
	w.hidden = create(workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "看不到的需求"})
	return w
}

func (w exportWorld) start(t *testing.T, input workitemquery.RecordExportInput) importexportbiz.RecordExport {
	t.Helper()
	export, err := w.exports.CreateRecordExport(t.Context(), importExportActorForTest(t, w.editor), w.project, input)
	must(t, err)
	if export.Status != importexportbiz.RecordExportQueued || export.ExportedRows != 0 || export.TotalRows != nil || export.FinishedAt != nil {
		t.Fatalf("unexpected new export: %+v", export)
	}
	return export
}

func (w exportWorld) get(t *testing.T, id string) importexportbiz.RecordExport {
	t.Helper()
	export, err := w.exports.RecordExport(t.Context(), importExportActorForTest(t, w.editor), w.project, id)
	must(t, err)
	return export
}

func (w exportWorld) runNext(t *testing.T) {
	t.Helper()
	worked, err := w.exports.RunNextRecordExport(t.Context())
	must(t, err)
	if !worked {
		t.Fatal("no export was due")
	}
}

func (w exportWorld) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	_, err := w.db.ExecContext(t.Context(), statement, args...)
	must(t, err)
}

func wantExportError(t *testing.T, err error, status int, code string) {
	t.Helper()
	failure, ok := errs.As(err)
	if !ok || failure.Status != status || failure.Code != code {
		t.Fatalf("got %v, want %d %s", err, status, code)
	}
}

func TestRecordExportFileAndAccessOnPostgres(t *testing.T) {
	w := newExportWorld(t)
	ctx := t.Context()
	editor, admin := importExportActorForTest(t, w.editor), importExportActorForTest(t, w.admin)
	input := workitemquery.RecordExportInput{Columns: []string{"__id", "__title", "priority", "secret"}, Format: "csv"}

	_, err := w.exports.CreateRecordExport(ctx, editor, w.project, workitemquery.RecordExportInput{
		Columns: []string{"__title"}, Format: "csv", Query: &workitemquery.RecordQueryInput{ViewID: "missing"},
	})
	if failure, ok := errs.As(err); !ok || failure.Status >= http.StatusInternalServerError {
		t.Fatalf("a missing view was queued: %v", err)
	}
	_, err = datafixture.NewExportService(platformdb.NewTxManager(w.db), nil).CreateRecordExport(ctx, editor, w.project, input)
	wantExportError(t, err, http.StatusServiceUnavailable, "file_storage_unavailable")

	export := w.start(t, input)
	_, err = w.exports.DownloadRecordExport(ctx, editor, w.project, export.ID)
	wantExportError(t, err, http.StatusConflict, "record_export_not_ready")
	w.runNext(t)
	ready := w.get(t, export.ID)
	if ready.Status != importexportbiz.RecordExportReady || ready.ExportedRows != 2 || ready.TotalRows == nil || *ready.TotalRows != 2 ||
		ready.SizeBytes == nil || ready.FinishedAt == nil || ready.ExpiresAt.Sub(ready.CreatedAt) != 24*time.Hour {
		t.Fatalf("unexpected finished export: %+v", ready)
	}
	direct, err := w.WorkItemQuery.ExportRecords(ctx, workItemQueryCaller(w.editor), w.project, input)
	must(t, err)
	if len(w.files.objects) != 1 {
		t.Fatalf("stored %d files", len(w.files.objects))
	}
	for key, content := range w.files.objects {
		if !bytes.Equal(content, direct.Content) || !bytes.Contains(content, []byte("绝密")) || bytes.Contains(content, []byte(w.hidden)) {
			t.Fatalf("%s differs from the direct export:\n%s\n%s", key, content, direct.Content)
		}
	}
	download, err := w.exports.DownloadRecordExport(ctx, editor, w.project, export.ID)
	must(t, err)
	if download.SizeBytes != *ready.SizeBytes || len(download.SHA256) != 64 || !strings.HasSuffix(download.Download.URL, "/"+download.FileName) ||
		!strings.HasPrefix(download.FileName, "work-items-") || !strings.HasSuffix(download.FileName, ".csv") {
		t.Fatalf("unexpected download: %+v", download)
	}

	// An export belongs to its member, whatever the role of the others.
	_, err = w.exports.RecordExport(ctx, admin, w.project, export.ID)
	wantExportError(t, err, http.StatusNotFound, "record_export_not_found")
	_, err = w.exports.DownloadRecordExport(ctx, admin, w.project, export.ID)
	wantExportError(t, err, http.StatusNotFound, "record_export_not_found")
	_, err = w.exports.CancelRecordExport(ctx, admin, w.project, export.ID)
	wantExportError(t, err, http.StatusNotFound, "record_export_not_found")
	list, err := w.exports.RecordExports(ctx, admin, w.project)
	must(t, err)
	if list.Items == nil || len(list.Items) != 0 {
		t.Fatalf("another member sees %+v", list.Items)
	}
	var created, downloaded int
	must(t, w.db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE event_type='work_item.export_created'),
		count(*) FILTER (WHERE event_type='work_item.export_downloaded') FROM audit_events
		WHERE (tenant_id,project_id,resource_id,actor_member_id)=($1,$2,$3,$4)`,
		w.editor.TenantID, w.project, export.ID, w.editor.MemberID).Scan(&created, &downloaded))
	if created != 1 || downloaded != 1 {
		t.Fatalf("recorded %d creations and %d downloads", created, downloaded)
	}

	formula := workitemquery.RecordExportInput{Columns: []string{"__title", "doubled"}, Format: "csv"}
	computed := w.start(t, formula)
	w.runNext(t)
	if !slices.ContainsFunc(slices.Collect(maps.Values(w.files.objects)), func(content []byte) bool { return bytes.Contains(content, []byte("8642")) }) {
		t.Fatal("no file holds the computed value")
	}
	_, err = w.exports.DownloadRecordExport(ctx, editor, w.project, computed.ID)
	must(t, err)

	// The file holds the secret column. It must not outlive the access to it.
	// The same holds for a value that was computed from a secret field.
	group, err := w.Identity.UpdateTenantPermissionGroup(ctx, testSubject(w.admin), "", w.secretGroup.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: w.secretGroup.Name, MemberIDs: []string{w.admin.MemberID}, Active: true, Revision: w.secretGroup.Revision,
	})
	must(t, err)
	_, err = w.exports.DownloadRecordExport(ctx, editor, w.project, export.ID)
	wantExportError(t, err, http.StatusConflict, "record_export_outdated")
	_, err = w.exports.DownloadRecordExport(ctx, editor, w.project, computed.ID)
	wantExportError(t, err, http.StatusConflict, "record_export_outdated")
	// Another formula in the current configuration does not change the file.
	setFormula := func(formula string) {
		t.Helper()
		_, err := w.db.ExecContext(ctx, `UPDATE field_defs SET formula=$3::jsonb WHERE (tenant_id,project_id)=($1,$2) AND id='doubled'`, w.admin.TenantID, w.project, formula)
		must(t, err)
	}
	setFormula(`{"resultKind":"number","expression":{"op":"literal","kind":"number","value":1}}`)
	_, err = w.exports.DownloadRecordExport(ctx, editor, w.project, computed.ID)
	wantExportError(t, err, http.StatusConflict, "record_export_outdated")
	setFormula(`{"resultKind":"number","expression":{"op":"add","args":[{"op":"field","fieldId":"salary"},{"op":"field","fieldId":"salary"}]}}`)
	computed = w.start(t, formula)
	w.runNext(t)
	_, err = w.exports.DownloadRecordExport(ctx, editor, w.project, computed.ID)
	must(t, err)

	// A file without the column stays available, also when the member may read
	// the column later.
	export = w.start(t, input)
	w.runNext(t)
	_, err = w.exports.DownloadRecordExport(ctx, editor, w.project, export.ID)
	must(t, err)
	_, err = w.Identity.UpdateTenantPermissionGroup(ctx, testSubject(w.admin), "", group.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: group.Name, MemberIDs: []string{w.admin.MemberID, w.editor.MemberID}, Active: true, Revision: group.Revision,
	})
	must(t, err)
	_, err = w.exports.DownloadRecordExport(ctx, editor, w.project, export.ID)
	must(t, err)

	// Deleting an unreadable row must not restore access to the file.
	own, err := w.WorkItems.Record(ctx, workItemActor(w.admin), w.project, w.own)
	must(t, err)
	_, err = w.WorkItems.UpdateRecord(ctx, workItemActor(w.admin), w.project, w.own, workitemtx.UpdateRecordTxInput{
		AssigneeIDs: []string{w.admin.MemberID}, Revision: own.Revision,
	})
	must(t, err)
	_, err = w.exports.DownloadRecordExport(ctx, editor, w.project, export.ID)
	wantExportError(t, err, http.StatusConflict, "record_export_outdated")
	must(t, w.WorkItems.DeleteRecord(ctx, workItemActor(w.admin), w.project, w.own, lifecycleFixtureRevision(t, w.World, w.admin, w.project, w.own)))
	_, err = w.exports.DownloadRecordExport(ctx, editor, w.project, export.ID)
	wantExportError(t, err, http.StatusConflict, "record_export_outdated")

	must(t, w.Definition.RemoveProjectMember(ctx, definitionActorForTest(w.admin), w.project, w.editor.MemberID))
	for _, call := range []func() error{
		func() error { _, err := w.exports.RecordExports(ctx, editor, w.project); return err },
		func() error { _, err := w.exports.RecordExport(ctx, editor, w.project, export.ID); return err },
		func() error { _, err := w.exports.DownloadRecordExport(ctx, editor, w.project, export.ID); return err },
		func() error { _, err := w.exports.CreateRecordExport(ctx, editor, w.project, input); return err },
	} {
		wantExportError(t, call(), http.StatusNotFound, "project_not_found")
	}
}

func TestRecordExportRequiresCompleteProofOnPostgres(t *testing.T) {
	w := newExportWorld(t)
	ctx := t.Context()
	admin := importExportActorForTest(t, w.admin)
	for _, column := range []string{"__parent", "__relation.blocks", "__relation_reverse.blocks", "__cross_space.related"} {
		_, err := w.exports.CreateRecordExport(ctx, admin, w.project, workitemquery.RecordExportInput{Columns: []string{"__title", column}})
		wantExportError(t, err, http.StatusBadRequest, "invalid_record_export")
	}
	export, err := w.exports.CreateRecordExport(ctx, admin, w.project, workitemquery.RecordExportInput{RecordIDs: []string{w.bug}})
	must(t, err)
	w.runNext(t)
	_, err = w.exports.DownloadRecordExport(ctx, admin, w.project, export.ID)
	must(t, err)
	wantOutdated := func() {
		t.Helper()
		_, err := w.exports.DownloadRecordExport(ctx, admin, w.project, export.ID)
		wantExportError(t, err, http.StatusConflict, "record_export_outdated")
	}
	w.exec(t, `UPDATE record_exports SET checked_fields='{}' WHERE id=$1::uuid`, export.ID)
	wantOutdated()
	w.exec(t, `UPDATE record_exports SET checked_fields='{__title,__parent}' WHERE id=$1::uuid`, export.ID)
	wantOutdated()
	w.exec(t, `UPDATE record_exports SET checked_fields='{__title}' WHERE id=$1::uuid`, export.ID)
	_, err = w.WorkItems.SetRecordArchived(ctx, workItemActor(w.admin), w.project, w.bug, lifecycleFixtureRevision(t, w.World, w.admin, w.project, w.bug), true)
	must(t, err)
	wantOutdated()
	// A row outside the original project also leaves no matching record.
	w.exec(t, `UPDATE record_exports SET record_ids=ARRAY[gen_random_uuid()] WHERE id=$1::uuid`, export.ID)
	wantOutdated()
	w.exec(t, `UPDATE record_exports SET record_ids='{}',hidden_fields='{}' WHERE id=$1::uuid`, export.ID)
	wantOutdated()
}

func TestRecordExportJobsOnPostgres(t *testing.T) {
	w := newExportWorld(t)
	ctx := t.Context()
	editor := importExportActorForTest(t, w.editor)
	input := workitemquery.RecordExportInput{Columns: []string{"__title"}, Format: "xlsx"}
	const due = `UPDATE background_job_leases SET available_at=clock_timestamp() WHERE queue_kind='record_export'`
	attempts := func(id string) (count int) {
		t.Helper()
		must(t, w.db.QueryRowContext(ctx, `SELECT attempts FROM record_exports WHERE id=$1::uuid`, id).Scan(&count))
		return count
	}
	finish := func(id string) {
		t.Helper()
		_, err := w.exports.CancelRecordExport(ctx, editor, w.project, id)
		must(t, err)
	}

	// An empty result is a file too.
	empty := w.start(t, workitemquery.RecordExportInput{Columns: []string{"__title"}, Format: "xlsx", Query: &workitemquery.RecordQueryInput{Search: "没有这样的标题"}})
	w.runNext(t)
	if got := w.get(t, empty.ID); got.Status != importexportbiz.RecordExportReady || got.ExportedRows != 0 || got.SizeBytes == nil {
		t.Fatalf("unexpected empty export: %+v", got)
	}

	// A member runs three at a time.
	var queued []string
	for range 3 {
		queued = append(queued, w.start(t, input).ID)
	}
	_, err := w.exports.CreateRecordExport(ctx, editor, w.project, input)
	wantExportError(t, err, http.StatusConflict, "record_export_busy")
	for _, id := range queued {
		finish(id)
	}
	if worked, err := w.exports.RunNextRecordExport(ctx); worked || err != nil {
		t.Fatalf("a canceled export ran: %t %v", worked, err)
	}

	// The storage fails: three attempts, then a failure that the member sees.
	broken := errors.New("storage is down")
	w.files.put = func(context.Context) error { return broken }
	failing := w.start(t, input)
	for attempt := 1; attempt <= 3; attempt++ {
		if worked, err := w.exports.RunNextRecordExport(ctx); !worked || !errors.Is(err, broken) || attempts(failing.ID) != attempt {
			t.Fatalf("attempt %d: %t %v, counted %d", attempt, worked, err, attempts(failing.ID))
		}
		if worked, err := w.exports.RunNextRecordExport(ctx); worked || err != nil {
			t.Fatalf("attempt %d repeats at once: %t %v", attempt, worked, err)
		}
		w.exec(t, due)
	}
	if got := w.get(t, failing.ID); got.Status != importexportbiz.RecordExportFailed || got.ErrorCode != "record_export_failed" || got.ErrorMessage == "" || got.FinishedAt == nil {
		t.Fatalf("unexpected failed export: %+v", got)
	}

	// A stopping process hands the export back. An expired attempt counts.
	stopping, stop := context.WithCancel(ctx)
	defer stop()
	w.files.put = func(ctx context.Context) error { stop(); <-ctx.Done(); return ctx.Err() }
	repeated := w.start(t, input)
	if worked, err := w.exports.RunNextRecordExport(stopping); !worked || err != nil || attempts(repeated.ID) != 0 {
		t.Fatalf("stopping: %t %v, counted %d", worked, err, attempts(repeated.ID))
	}
	w.exec(t, due)
	w.files.put = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if worked, err := w.exports.RunNextRecordExport(short); !worked || !errors.Is(err, context.DeadlineExceeded) || attempts(repeated.ID) != 1 {
		t.Fatalf("timeout: %t %v, counted %d", worked, err, attempts(repeated.ID))
	}
	// Three attempts that ended with their process do not start a fourth.
	w.exec(t, due)
	w.exec(t, `UPDATE record_exports SET status='running',attempts=3 WHERE id=$1::uuid`, repeated.ID)
	if worked, err := w.exports.RunNextRecordExport(ctx); worked || err != nil {
		t.Fatalf("a fourth attempt ran: %t %v", worked, err)
	}
	if got := w.get(t, repeated.ID); got.Status != importexportbiz.RecordExportFailed {
		t.Fatalf("unexpected abandoned export: %+v", got)
	}

	// Canceling wins over a file that is being stored. The cleanup removes it.
	var late importexportbiz.RecordExport
	w.files.put = func(context.Context) error { finish(late.ID); return nil }
	late = w.start(t, input)
	before := len(w.files.objects)
	w.runNext(t)
	if got := w.get(t, late.ID); got.Status != importexportbiz.RecordExportCanceled || got.SizeBytes != nil || len(w.files.objects) != before+1 {
		t.Fatalf("unexpected canceled export: %+v with %d files", got, len(w.files.objects))
	}
	clean := func(want int64) {
		t.Helper()
		count, err := w.exports.CleanupExpiredRecordExports(ctx)
		must(t, err)
		if count != want {
			t.Fatalf("cleaned %d exports, want %d", count, want)
		}
	}
	clean(0)
	w.exec(t, `UPDATE record_exports SET cleanup_at=now() WHERE id=$1::uuid`, late.ID)
	clean(1)
	if w.get(t, late.ID); len(w.files.objects) != before {
		t.Fatalf("%d files remain, want %d", len(w.files.objects), before)
	}
	clean(0)
	w.exec(t, `UPDATE record_exports SET created_at=now()-interval '25 hours',cleanup_at=now()-interval '1 hour',expires_at=now()-interval '1 hour'`)
	_, err = w.exports.RecordExport(ctx, editor, w.project, empty.ID)
	wantExportError(t, err, http.StatusNotFound, "record_export_not_found")
	count, err := w.exports.CleanupExpiredRecordExports(ctx)
	must(t, err)
	var rows, leases int
	must(t, w.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM record_exports),
		(SELECT count(*) FROM background_job_leases WHERE queue_kind='record_export')`).Scan(&rows, &leases))
	if count == 0 || rows != 0 || leases != 0 || len(w.files.objects) != 0 {
		t.Fatalf("after expiry: cleaned %d, %d rows, %d leases, %d files", count, rows, leases, len(w.files.objects))
	}

	// Only the latest exports are kept.
	w.files.put = nil
	var ids []string
	for range 21 {
		ids = append(ids, w.start(t, input).ID)
		w.runNext(t)
	}
	list, err := w.exports.RecordExports(ctx, editor, w.project)
	must(t, err)
	listed := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		listed = append(listed, item.ID)
	}
	slices.Reverse(listed)
	if !slices.Equal(listed, ids[1:]) {
		t.Fatalf("listed %v, want %v", listed, ids[1:])
	}
}
