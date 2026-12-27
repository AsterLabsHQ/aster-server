package importexport_test

import (
	"strings"
	"testing"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordImportApplicationGrantEpochAndSecretRotationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	project := createApplicationImportProject(t, repo, admin, "应用导入授权代际")
	scopes := []string{"work_items:write", "work_items:read"}
	credential := installLinkTestApplication(t, repo, admin, project, "应用导入授权代际", "editor", scopes)
	actor := issueEventTestPrincipal(t, repo, credential, scopes)

	session, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, actor), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID: "bug", FileName: "authorization-epoch.csv",
		Content: strings.NewReader("__title,priority\n名称,优先级\n已获授权的第一条,normal\n重新授权后不能续跑的第二条,normal\n"),
	})
	must(t, err)
	preview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, actor), project.ID, session.ID)
	must(t, err)
	if preview.CreatableRows != 2 {
		t.Fatalf("expected two creatable rows: %+v", preview)
	}
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, actor), project.ID, session.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash: preview.PreviewHash, IdempotencyKey: "authorization-epoch",
	})
	must(t, err)

	_, err = repo.OpenPlatform.RotateApplicationSecret(ctx, testSubject(admin), admin.RequestID, credential.Installation.ID)
	must(t, err)
	if _, err := repo.OpenPlatform.ApplicationIdentity(ctx, testBearer(actor)); err == nil {
		t.Fatal("original application token remained valid after rotation")
	}
	worked, err := importer.RunNextRecordImportWithLimits(ctx, 100, 0)
	must(t, err)
	if !worked {
		t.Fatal("the approved session did not run after secret rotation")
	}
	progress, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID)
	must(t, err)
	if progress.Status != importexport.RecordImportStatusRunning || progress.CreatedRows != 1 {
		t.Fatalf("expected first batch to create a single row: %+v", progress)
	}

	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, credential.Installation.ID, project.ID))
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	worked, err = importer.RunNextRecordImport(ctx)
	must(t, err)
	if !worked {
		t.Fatal("the worker did not finalize the session from the previous grant")
	}
	completed, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID)
	must(t, err)
	if completed.Status != importexport.RecordImportStatusPartiallySucceeded || completed.CreatedRows != 1 ||
		completed.SkippedRows != 1 || completed.ErrorCode != "record_import_authorization_changed" {
		t.Fatalf("unexpected result after project grant reissue: %+v", completed)
	}
	worked, err = importer.RunNextRecordImport(ctx)
	must(t, err)
	if worked {
		t.Fatal("the previous grant's session could still run")
	}

	var created, summaries int
	must(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE a.event_type='work_item.created' AND a.details->>'importId'=$3),
		count(*) FILTER (WHERE a.event_type='work_item.import_completed' AND a.resource_id=$3)
		FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
		WHERE a.tenant_id=$1 AND a.project_id=$2 AND a.actor_installation_id=$4
		AND a.actor_application_id=$5`,
		admin.TenantID, project.ID, session.ID, credential.Installation.ID, actor.AppID).Scan(&created, &summaries))
	if created != 1 || summaries != 1 {
		t.Fatalf("expected one row and one completion with historical installation attribution, got %d and %d", created, summaries)
	}
}
