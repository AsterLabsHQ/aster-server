package server_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestDevelopmentLinksOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "development-links"}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "fang", RequestID: "development-links"}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou", RequestID: "development-links"}
	project, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{Name: "开发链接项目", TemplateID: "software"})
	must(t, err)
	for _, member := range []struct{ id, role string }{{viewer.MemberID, "viewer"}, {editor.MemberID, "editor"}} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member.id, member.role)
		must(t, err)
	}
	_, err = editAPITestProjectDefinition(t, world, owner, project.ID, func(definition *configmodel.ProjectDefinition) {
		for i := range definition.Types {
			if definition.Types[i].ID == "bug" {
				definition.Types[i].Visibility = "participants"
			}
		}
	})
	must(t, err)
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	config.RecordNumberSeries = []configmodel.RecordNumberSeries{{ID: "delivery", Prefix: "REQ", TypeIDs: []string{"requirement", "bug"}}}
	_, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, owner), project.ID, projectContent(config))
	must(t, err)
	create := func(typeID, title string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title}, "")
		must(t, err)
		return record
	}
	first, second, hidden := create("requirement", "登录页改版"), create("requirement", "注册页改版"), create("bug", "仅参与者可见")
	if first.DisplayCode != "REQ-1" || second.DisplayCode != "REQ-2" || hidden.DisplayCode != "REQ-3" {
		t.Fatalf("unexpected codes %q %q %q", first.DisplayCode, second.DisplayCode, hidden.DisplayCode)
	}
	scopes := []string{"work_items:read", "work_items:write"}
	application := issueReviewSubscriber(t, world.OpenPlatform, installAutomationApp(t, world, owner, project, "代码平台", "editor", scopes), scopes)

	const address = "https://code.example.com/aster/web/pull/7"
	report := func(actor testworld.Actor, input workitemmodel.DevelopmentLinkInput) (workitemmodel.DevelopmentLinkReport, error) {
		return world.WorkItems.ReportDevelopmentLink(ctx, workItemActorForAPITest(t, actor), project.ID, input)
	}
	list := func(actor testworld.Actor, recordID string) []workitemmodel.DevelopmentLink {
		t.Helper()
		links, err := world.WorkItems.DevelopmentLinks(ctx, workItemActorForAPITest(t, actor), project.ID, recordID)
		must(t, err)
		return links
	}
	events := func(kind string) int {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,event_type)=($1,$2,$3)`,
			owner.TenantID, project.ID, "work_item.development_link_"+kind).Scan(&count))
		return count
	}

	open := workitemmodel.DevelopmentLinkInput{Kind: "pull_request", URL: address, Title: "REQ-1 新登录页", State: "open",
		DisplayCodes: []string{"req-1", "REQ-3", "UTF-8", "nothing"}, RecordIDs: []string{first.ID, second.ID}}
	got, err := report(application, open)
	must(t, err)
	if len(got.Items) != 2 || got.Items[0].RecordID != first.ID || got.Items[1].RecordID != second.ID || got.Items[0].State != "open" {
		t.Fatalf("wrong accepted items: %+v", got.Items)
	}
	want := []workitemmodel.DevelopmentLinkRejection{{DisplayCode: "REQ-3", Code: "record_not_found"},
		{DisplayCode: "UTF-8", Code: "record_not_found"}, {DisplayCode: "nothing", Code: "record_not_found"}}
	if !slices.Equal(got.Rejections, want) {
		t.Fatalf("got rejections %+v, want %+v", got.Rejections, want)
	}
	again, err := report(application, open)
	must(t, err)
	if !slices.Equal(again.Items, got.Items) || events("added") != 2 || events("updated") != 0 {
		t.Fatalf("a repeated report changed the links: %+v", again.Items)
	}

	// The merge names one work item and still reaches the other.
	merged := workitemmodel.DevelopmentLinkInput{Kind: "pull_request", URL: address, Title: "REQ-1 新登录页", State: "merged", DisplayCodes: []string{"REQ-1"}}
	_, err = report(editor, merged)
	must(t, err)
	links := list(viewer, second.ID)
	if len(links) != 1 || links[0].State != "merged" || links[0].ID != got.Items[1].ID || events("updated") != 2 {
		t.Fatalf("the merge did not reach the other work item: %+v", links)
	}
	commit := workitemmodel.DevelopmentLinkInput{Kind: "commit", URL: "https://code.example.com/aster/web/commit/1a2b", Title: "修正按钮", RecordIDs: []string{hidden.ID}}
	_, err = report(owner, commit)
	must(t, err)
	if links := list(owner, hidden.ID); len(links) != 1 || links[0].State != "" || links[0].Kind != "commit" {
		t.Fatalf("wrong commit: %+v", links)
	}
	for _, reader := range []testworld.Actor{viewer, application} {
		_, err = world.WorkItems.DevelopmentLinks(ctx, workItemActorForAPITest(t, reader), project.ID, hidden.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	}
	_, err = report(viewer, merged)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")

	remove := func(actor testworld.Actor, recordID, linkID string) error {
		return world.WorkItems.DeleteDevelopmentLink(ctx, workItemActorForAPITest(t, actor), project.ID, recordID, linkID)
	}
	requireDomainError(t, remove(viewer, first.ID, got.Items[0].ID), http.StatusForbidden, "project_read_only")
	must(t, remove(editor, second.ID, got.Items[0].ID))
	if len(list(editor, first.ID)) != 1 {
		t.Fatal("a link of another work item was removed")
	}
	must(t, remove(editor, first.ID, got.Items[0].ID))
	must(t, remove(editor, first.ID, got.Items[0].ID))
	if len(list(editor, first.ID)) != 0 || len(list(editor, second.ID)) != 1 || events("removed") != 1 {
		t.Fatal("removal touched other links or repeated its event")
	}

	_, err = db.ExecContext(ctx, `INSERT INTO record_development_links (tenant_id,project_id,record_id,id,kind,url,title)
		SELECT $1,$2,$3::uuid,gen_random_uuid(),'commit','https://code.example.com/commit/'||n,'提交' FROM generate_series(1,100) n`,
		owner.TenantID, project.ID, first.ID)
	must(t, err)
	full, err := report(editor, merged)
	must(t, err)
	if len(full.Items) != 0 || !slices.Equal(full.Rejections, []workitemmodel.DevelopmentLinkRejection{{DisplayCode: "REQ-1", Code: "development_link_limit"}}) {
		t.Fatalf("a full work item accepted another link: %+v", full)
	}

	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, second.ID, lifecycleFixtureRevision(t, world, owner, project.ID, second.ID), true)
	must(t, err)
	archived, err := report(owner, workitemmodel.DevelopmentLinkInput{Kind: "branch", URL: "https://code.example.com/aster/web/tree/login", Title: "login", RecordIDs: []string{second.ID}})
	must(t, err)
	if len(archived.Items) != 0 || archived.Rejections[0].RecordID != second.ID || archived.Rejections[0].Code != "record_not_found" {
		t.Fatalf("an archived work item accepted a link: %+v", archived)
	}
	requireDomainError(t, remove(owner, second.ID, got.Items[1].ID), http.StatusNotFound, "record_not_found")
	if len(list(viewer, second.ID)) != 1 {
		t.Fatal("a member cannot read the links of an archived work item")
	}
	_, err = world.WorkItems.DevelopmentLinks(ctx, workItemActorForAPITest(t, application), project.ID, second.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
}
