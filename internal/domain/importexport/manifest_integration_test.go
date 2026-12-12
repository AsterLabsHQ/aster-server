package importexport_test

import (
	"bytes"
	"strings"
	"testing"

	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/domain/importexport"
	"ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/testworld/projectfixture"
)

func TestMediaManifestPartialSuccessOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	owner := definitionActorForTest(admin)
	actor := importExportActorForTest(t, admin)
	space, err := world.Definition.CreateSpace(ctx, owner, "Manifest")
	must(t, err)
	definition := projectfixture.SampleDefinition()
	definition.Types[0].VersionedMedia = true
	release, err := projectfixture.PublishTemplate(ctx, world.Definition, owner, space.ID, definition)
	must(t, err)
	project, err := world.Definition.CreateProject(ctx, owner, configmodel.CreateProjectInput{Name: "Manifest", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)

	exec := func(query string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, query, args...)
		must(t, err)
	}
	exec(`INSERT INTO file_quotas (tenant_id,project_id,reserved_bytes) VALUES ($1,$2,4)`, admin.TenantID, project.ID)
	upload := func(name, member string) string {
		t.Helper()
		uploadID, err := id.NewString()
		must(t, err)
		exec(`INSERT INTO file_uploads (tenant_id,project_id,id,member_id,idempotency_key,original_name,object_key,
size_bytes,sha256,state,verified_at,expires_at) VALUES ($1,$2,$3::uuid,$4,$5,$6,$5,1,sha256('x'::bytea),'verified',now(),now()+interval '1 hour')`,
			admin.TenantID, project.ID, uploadID, member, uploadID, name)
		return uploadID
	}
	good := upload("café.mov", admin.MemberID)
	invalid := upload("private.mov", admin.MemberID)
	expires := upload("late.mov", admin.MemberID)
	foreign := upload("foreign.mov", "zhou")
	manifest := importexport.MediaManifest{TypeID: "bug", PathFieldID: "evidence",
		SegmentMappings: []importexport.SegmentMapping{{Segment: 1, FieldID: "priority"}},
		Rows: []importexport.ManifestRow{
			{UploadID: good, RelativePath: "normal\\场景\\cafe\u0301.mov", Description: "交付说明"},
			{UploadID: invalid, RelativePath: "unknown/private.mov", Description: "private-text"},
			{UploadID: expires, RelativePath: "urgent/late.mov"},
		}}
	importer := world.ImportExport
	for _, bad := range []importexport.ManifestRow{
		{UploadID: foreign, RelativePath: "normal/foreign.mov"},
		{UploadID: good, RelativePath: "normal/wrong.mov"},
	} {
		m := manifest
		m.Rows = []importexport.ManifestRow{bad}
		_, err := importer.CreateRecordImport(ctx, actor, project.ID, importexport.CreateRecordImportInput{Manifest: &m})
		assertImportErrorCode(t, err, 422, "invalid_media_manifest")
		if !strings.Contains(err.Error(), "1") {
			t.Fatalf("missing row number: %v", err)
		}
	}
	var count int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_import_sessions WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID).Scan(&count))
	if count != 0 {
		t.Fatalf("%d sessions created for malformed manifests", count)
	}

	session, err := importer.CreateRecordImport(ctx, actor, project.ID, importexport.CreateRecordImportInput{Manifest: &manifest})
	must(t, err)
	if session.SourceFormat != "media_manifest" || session.FileFormat != "json" || session.HeaderMode != "id" || session.HeaderRows != 1 || session.TotalRows != 3 {
		t.Fatalf("unexpected session: %+v", session)
	}
	preview, err := importer.PreviewRecordImport(ctx, actor, project.ID, session.ID)
	must(t, err)
	if preview.CreatableRows != 2 || preview.ErrorRows != 1 || preview.RowErrors[0].RowNumber != 2 {
		t.Fatalf("preview: %+v", preview)
	}
	request := importexport.ApplyRecordImportInput{PreviewHash: preview.PreviewHash, IdempotencyKey: "apply"}
	exec(`UPDATE file_uploads SET sha256=sha256('y'::bytea) WHERE id=$1`, good)
	_, err = importer.ApplyRecordImport(ctx, actor, project.ID, session.ID, request)
	assertImportErrorCode(t, err, 409, "stale_import_preview")
	exec(`UPDATE file_uploads SET sha256=sha256('x'::bytea) WHERE id=$1`, good)
	_, err = importer.ApplyRecordImport(ctx, actor, project.ID, session.ID, request)
	must(t, err)

	// Expire a previously valid row after admission, before the worker claims
	// the upload. The creation transaction must roll back the staged work item.
	exec(`UPDATE file_uploads SET created_at=now()-interval '2 hours',expires_at=now()-interval '1 hour' WHERE id=$1`, expires)
	drainRecordImports(t, ctx, importer, 8)
	result, err := importer.RecordImport(ctx, actor, project.ID, session.ID)
	must(t, err)
	if result.Status != "partially_succeeded" || result.CreatedRows != 1 || result.FailedRows != 2 || len(result.Versions) != 1 || result.Versions[0].RowNumber != 1 || result.Versions[0].Kind != "record_version" {
		t.Fatalf("results: %+v", result)
	}
	replayed, err := importer.ApplyRecordImport(ctx, actor, project.ID, session.ID, request)
	must(t, err)
	if replayed.CreatedRows != 1 {
		t.Fatalf("unexpected replay: %+v", replayed)
	}
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID).Scan(&count))
	if count != 1 {
		t.Fatalf("unexpected records (including shells): %d", count)
	}
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM file_objects WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID).Scan(&count))
	if count != 1 {
		t.Fatalf("unexpected file claims: %d", count)
	}
	ref := result.Versions[0]
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records r JOIN record_versions v
ON (v.tenant_id,v.project_id,v.record_id)=(r.tenant_id,r.project_id,r.id)
JOIN file_uploads u ON (u.tenant_id,u.project_id,u.id)=(v.tenant_id,v.project_id,v.file_id)
JOIN media_runs m ON (m.tenant_id,m.project_id,m.file_id)=(u.tenant_id,u.project_id,u.id)
WHERE r.id=$1 AND v.id=$2 AND v.file_id=$3 AND r.media_version_no=1 AND v.version_no=1
AND r.title='café.mov' AND r.attributes->>'evidence'='normal/场景' AND r.attributes->>'priority'='normal'
AND v.description='交付说明' AND u.state='committed' AND m.state='queued'`, ref.RecordID, ref.VersionID, good).Scan(&count))
	if count != 1 {
		t.Fatalf("missing committed first version: %+v", ref)
	}
	var reserved, used int
	must(t, db.QueryRowContext(ctx, `SELECT reserved_bytes,used_bytes FROM file_quotas WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID).Scan(&reserved, &used))
	if reserved != 3 || used != 1 {
		t.Fatalf("quota leak: reserved=%d used=%d", reserved, used)
	}
	report, err := importer.RecordImportErrors(ctx, actor, project.ID, session.ID, "")
	must(t, err)
	for _, secret := range []string{"private.mov", "private-text", "late.mov", expires, invalid} {
		if bytes.Contains(report.Content, []byte(secret)) {
			t.Fatal("report disclosed manifest data")
		}
	}
	exec(`UPDATE records SET archived_at=now() WHERE id=$1`, ref.RecordID)
	result, err = importer.RecordImport(ctx, actor, project.ID, session.ID)
	must(t, err)
	if len(result.Versions) != 0 {
		t.Fatal("archived record leaked via session")
	}

	// Queue a manifest from an application. The worker has a queued grant,
	// not an interactive bearer. A different grant cannot reuse old files.
	scopes := []string{"work_items:read", "work_items:write"}
	installed := installLinkTestApplication(t, world, admin, project, "Media import", "editor", scopes)
	app := importExportActorForTest(t, issueEventTestPrincipal(t, world, installed, scopes))
	appUpload, err := id.NewString()
	must(t, err)
	exec(`UPDATE file_quotas SET reserved_bytes=reserved_bytes+1 WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID)
	exec(`INSERT INTO file_uploads(tenant_id,project_id,id,installation_id,authorization_id,idempotency_key,original_name,object_key,size_bytes,sha256,state,verified_at,expires_at)
        SELECT tenant_id,project_id,$4::uuid,installation_id,authorization_id,$5,'app.mov',$5,1,sha256('x'::bytea),'verified',now(),now()+interval '1 hour'
        FROM application_project_grants WHERE (tenant_id,project_id,installation_id)=($1,$2,$3)`, admin.TenantID, project.ID, installed.Installation.ID, appUpload, appUpload)
	appSession, err := importer.CreateRecordImport(ctx, app, project.ID, importexport.CreateRecordImportInput{Manifest: &importexport.MediaManifest{
		TypeID: "bug", Rows: []importexport.ManifestRow{{UploadID: appUpload, RelativePath: "app.mov"}},
	}})
	must(t, err)
	appPreview, err := importer.PreviewRecordImport(ctx, app, project.ID, appSession.ID)
	must(t, err)
	if appPreview.CreatableRows != 1 {
		t.Fatalf("application preview: %+v", appPreview)
	}
	_, err = importer.ApplyRecordImport(ctx, app, project.ID, appSession.ID, importexport.ApplyRecordImportInput{PreviewHash: appPreview.PreviewHash, IdempotencyKey: "app-apply"})
	must(t, err)
	drainRecordImports(t, ctx, importer, 4)
	appResult, err := importer.RecordImport(ctx, app, project.ID, appSession.ID)
	must(t, err)
	if appResult.Status != "succeeded" || len(appResult.Versions) != 1 {
		t.Fatalf("application failed: %+v", appResult)
	}
	writeOnly := importExportActorForTest(t, issueEventTestPrincipal(t, world, installed, []string{"work_items:write"}))
	filtered, err := importer.RecordImport(ctx, writeOnly, project.ID, appSession.ID)
	must(t, err)
	if len(filtered.Versions) != 0 {
		t.Fatal("receipt exposed a version without read scope")
	}
}
