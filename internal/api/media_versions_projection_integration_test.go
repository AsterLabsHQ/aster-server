package api_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/platform/schema"
	queryviews "ones.local/backend/internal/query/views"
	queryworkitem "ones.local/backend/internal/query/workitem"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/attachmentfixture"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/viewskit"
	"ones.local/backend/internal/workitemkit"
)

func TestCurrentMediaVersionsProjectionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	store := attachmentfixture.Open(t, time.Now)
	world := projectfixture.New(db, store.WorkItemOption())
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	owner := definitionActorForAPITest(t, admin)
	space, err := world.Definition.CreateSpace(ctx, owner, "媒体视图")
	must(t, err)
	d := projectfixture.SampleDefinition()
	d.Types[0].VersionedMedia = true
	d.Types[0].MediaFieldPolicy = &configmodel.MediaFieldPolicy{ReadRoleIDs: []string{"qa"}}
	d.Relations = append(d.Relations, configmodel.Relation{ID: "shots", Name: "下级", ReverseName: "上级", SourceTypeID: "bug", TargetTypeID: "bug", Hierarchy: true})
	d.HierarchyTrees = []configmodel.ProjectHierarchyTree{{ID: "cut", Name: "剪辑树", RootTypeID: "bug", Levels: []configmodel.ProjectHierarchyTreeLevel{{Kind: "hierarchy", TypeID: "bug", RelationID: "shots"}}}}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{SpaceID: space.ID, Name: "分镜"}, d)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, owner, project.ID, reader.MemberID, "viewer")
	must(t, err)
	cols := []string{"__thumbnail", "__status"}
	saved := viewskit.ViewInput{Name: "版本列表", Visibility: "shared", TypeID: "bug", Mode: "list", Columns: &cols}
	list, err := world.Views.CreateView(ctx, viewsActorForAPITest(t, admin), project.ID, saved)
	must(t, err)
	saved.Name, saved.Mode = "版本树", "tree"
	saved.Tree = &viewskit.ProjectTreeViewSettings{TreeID: "cut", Depth: 2}
	tree, err := world.Views.CreateView(ctx, viewsActorForAPITest(t, admin), project.ID, saved)
	must(t, err)
	author := workItemActorForAPITest(t, admin)
	viewer := workItemActorForAPITest(t, reader)
	create := func(title string, roles map[string][]string) string {
		t.Helper()
		item, err := world.WorkItems.CreateRecord(ctx, author, project.ID, workitemkit.CreateWorkItemInput{Title: title, TypeID: "bug", RoleAssignments: roles}, "")
		must(t, err)
		return item.ID
	}
	allowed := create("可见", map[string][]string{"qa": {reader.MemberID}})
	hidden := create("未指派", nil)
	read := func(id string) workitemkit.Record {
		t.Helper()
		item, err := world.WorkItems.Record(ctx, viewer, project.ID, id)
		must(t, err)
		return item
	}
	query := func(columns *[]string) queryworkitem.RecordQueryPage {
		t.Helper()
		page, err := world.WorkItemQuery.QueryRecords(ctx, queryworkitem.MemberCaller(viewer.Subject), project.ID, queryworkitem.RecordQueryInput{ViewID: list.ID, FieldIDs: columns})
		must(t, err)
		return page
	}
	queryTree := func() queryviews.TreePage {
		t.Helper()
		page, err := world.ViewsRead.QueryProjectViewTree(ctx, queryviews.MemberCaller(viewer.Subject), project.ID, tree.ID, queryviews.TreeQuery{})
		must(t, err)
		return page
	}
	appendVersion := func(id, name string) (string, string) {
		t.Helper()
		file := attachmentfixture.Upload(t, db, store, world.WorkItems, author, project.ID, name, []byte(name))
		version, err := world.WorkItems.AppendRecordVersion(ctx, author, project.ID, id, workitemkit.VersionInput{UploadID: file.ID}, name)
		must(t, err)
		return version.VersionID, version.RunID
	}
	ready := func(run string) {
		t.Helper()
		_, err := db.ExecContext(ctx, `UPDATE media_runs SET state='ready', manifest='{"kind":"image"}',attempt_id='test',
			output_bytes=100,finished_at=now() WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, admin.TenantID, project.ID, run)
		must(t, err)
	}
	// Compare the entire visible detail, page and tree including revisions.
	snapshot := func() string {
		t.Helper()
		item := read(hidden)
		detail := workitemkit.WorkItemSnapshot{Record: item, Revision: item.WorkItemRevision}
		raw, err := json.Marshal([]any{detail, query(nil), queryTree()})
		must(t, err)
		return string(raw)
	}
	before := snapshot()
	_, privateRun := appendVersion(hidden, "private.png")
	ready(privateRun)
	if after := snapshot(); before != after {
		t.Fatal("hidden media changed an authorized response")
	}
	settings, err := world.ViewsRead.View(ctx, viewer.Subject, project.ID, list.ID)
	must(t, err)
	if settings.Columns == nil || slices.Contains(*settings.Columns, "__thumbnail") {
		t.Fatal("field-scoped thumbnail disclosed in unscoped settings")
	}
	_, late := appendVersion(allowed, "late.png")
	second, current := appendVersion(allowed, "current.png")
	ready(late)
	assertCurrent := func(value *configmodel.MediaVersions, state string) {
		t.Helper()
		if value == nil {
			t.Fatal("missing current version")
		}
		v := value.Current
		if v.VersionNo != 2 || v.RecordID != allowed || v.VersionID != second || v.RunID != current || v.State != state || v.Kind != "record_version" {
			t.Fatalf("wrong current version %+v", v)
		}
		if state == "ready" {
			if v.Thumbnail == nil || v.Thumbnail.Name != "thumb.png" || v.Thumbnail.RunID != current ||
				!strings.HasSuffix(v.Thumbnail.Path, "/records/"+allowed+"/versions/"+second+":preview") {
				t.Fatalf("wrong preview locator %+v", v.Thumbnail)
			}
		} else if v.Thumbnail != nil {
			t.Fatal("thumbnail from another version appeared")
		}
	}
	assertCurrent(read(allowed).MediaVersions, "queued")
	ready(current)
	assertCurrent(read(allowed).MediaVersions, "ready")
	items := query(nil).Items
	rows := queryTree().Rows
	if len(items) != 2 || len(rows) != 2 {
		t.Fatal("field access changed row visibility")
	}
	for _, item := range items {
		if item.ID == allowed {
			assertCurrent(item.MediaVersions, "ready")
		} else if item.MediaVersions != nil {
			t.Fatal("hidden list preview")
		}
	}
	for _, row := range rows {
		if row.Record.ID == allowed {
			assertCurrent(row.Record.MediaVersions, "ready")
		} else if row.Record.MediaVersions != nil {
			t.Fatal("hidden tree preview")
		}
	}
	for _, item := range query(&[]string{"priority"}).Items {
		if item.MediaVersions != nil {
			t.Fatal("explicit field selection ignored")
		}
	}
	must(t, world.WorkItems.DeleteRecord(ctx, author, project.ID, allowed, lifecycleFixtureRevision(t, world, admin, project.ID, allowed)))
	if len(query(nil).Items) != 1 || len(queryTree().Rows) != 1 {
		t.Fatal("recycled item was projected")
	}
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, author, project.ID, allowed, recycleFixtureRevision(t, world, admin, project.ID, allowed))
	must(t, err)
	assertCurrent(read(allowed).MediaVersions, "ready")
	_, failed := appendVersion(allowed, "failed.png")
	_, err = db.ExecContext(ctx, `UPDATE media_runs SET state='failed',failure_code='invalid_media',finished_at=now() WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, admin.TenantID, project.ID, failed)
	must(t, err)
	last := read(allowed).MediaVersions
	if last == nil || last.Current.RunID != failed || last.Current.Thumbnail != nil || last.Current.FailureCode != "invalid_media" {
		t.Fatalf("failure exposed an earlier preview %+v", last)
	}
}
