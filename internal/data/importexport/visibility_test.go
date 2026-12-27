package importexport_test

import (
	"net/http"
	"strings"
	"testing"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestUpdateSessionResponsesRequireApplicationReadOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	project := createApplicationImportProject(t, world, admin, "应用读取更新结果")
	item, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "待修改",
	}, "")
	must(t, err)
	scopes := []string{"work_items:write", "work_items:read"}
	cred := installLinkTestApplication(t, world, admin, project, "应用导入结果", "editor", scopes)
	full := importExportActorForTest(t, issueEventTestPrincipal(t, world, cred, scopes))
	write := importExportActorForTest(t, issueEventTestPrincipal(t, world, cred, scopes[:1]))
	service := world.ImportExport
	session, err := service.CreateRecordImport(ctx, full, project.ID, importexportbiz.CreateRecordImportInput{
		TypeID: "bug", Mode: "update", FileName: "scope.csv", Content: strings.NewReader("__id,__title\n" + item.ID + ",已修改\n"),
	})
	must(t, err)
	preview, err := service.PreviewRecordImport(ctx, full, project.ID, session.ID)
	must(t, err)
	_, err = service.RecordImport(ctx, write, project.ID, session.ID)
	assertImportErrorCode(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = service.RecordImportErrors(ctx, write, project.ID, session.ID, importexportbiz.RecordImportFormatCSV)
	assertImportErrorCode(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = service.CancelRecordImport(ctx, write, project.ID, session.ID)
	assertImportErrorCode(t, err, http.StatusForbidden, "insufficient_scope")
	request := importexportbiz.ApplyRecordImportInput{PreviewHash: preview.PreviewHash, IdempotencyKey: "scoped"}
	_, err = service.ApplyRecordImport(ctx, full, project.ID, session.ID, request)
	must(t, err)
	_, err = service.ApplyRecordImport(ctx, write, project.ID, session.ID, request)
	assertImportErrorCode(t, err, http.StatusForbidden, "insufficient_scope")
}
