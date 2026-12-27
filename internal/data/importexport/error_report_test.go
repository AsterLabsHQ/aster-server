package importexport_test

import (
	"bytes"
	"encoding/csv"
	"strings"
	"testing"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestUpdateReportRechecksTargetVisibilityOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	project := createApplicationImportProject(t, world, admin, "历史诊断权限")
	_, err := world.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	item, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "private-case", Title: "仅参与者可读", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	actor := importExportActorForTest(t, editor)
	session, err := world.ImportExport.CreateRecordImport(ctx, actor, project.ID, importexportbiz.CreateRecordImportInput{
		TypeID: item.TypeID, Mode: "update", FileName: "private.csv",
		Content: strings.NewReader("__id,__title\n" + item.ID + "," + strings.Repeat("一", 201) + "\n" + item.ID + ",修改二\n01950000-0000-7000-8000-000000000999,未知\n"),
	})
	must(t, err)
	preview, err := world.ImportExport.PreviewRecordImport(ctx, actor, project.ID, session.ID)
	must(t, err)
	if preview.ErrorRows != 3 {
		t.Fatalf("unexpected error rows: %+v", preview)
	}
	report := func() [][]string {
		t.Helper()
		file, err := world.ImportExport.RecordImportErrors(ctx, actor, project.ID, session.ID, importexportbiz.RecordImportFormatCSV)
		must(t, err)
		rows, err := csv.NewReader(bytes.NewReader(file.Content)).ReadAll()
		must(t, err)
		if len(rows) != 4 || len(rows[0]) != 3 {
			t.Fatalf("unexpected report: %+v", rows)
		}
		return rows
	}
	if rows := report(); !strings.Contains(rows[1][2], "同一工作项") {
		t.Fatalf("missing duplicate error: %+v", rows)
	}
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{
		Revision: item.Revision, AssigneeIDs: []string{},
	})
	must(t, err)
	rows := report()
	if !strings.Contains(rows[1][2], "标题应为") || !strings.HasSuffix(rows[1][2], rows[3][2]) ||
		strings.Contains(rows[1][2], "同一工作项") || rows[2][2] != rows[3][2] || !strings.Contains(rows[3][2], "工作项不存在或无法访问") {
		t.Fatalf("historical duplicates disclosed hidden item: %+v", rows)
	}
}
