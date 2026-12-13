package server_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordHierarchyLinkWritesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "父子关系")
	must(t, err)
	project, err := world.Definition.CreateProject(ctx, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{Name: "父子关系", SpaceID: space.ID})
	must(t, err)
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	one := 1
	config, err := publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, owner), project.ID, configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			{ID: "issue", Key: "issue", Name: "事项"},
			{ID: "private-parent", Key: "private-parent", Name: "受限父项", Visibility: "participants"},
		},
		Relations: []configmodel.Relation{
			{ID: "issue-child", Name: "子项", ReverseName: "父项", SourceTypeID: "issue", TargetTypeID: "issue",
				TargetMax: &one, Hierarchy: true},
			{ID: "private-child", Name: "下属事项", ReverseName: "受限父项", SourceTypeID: "private-parent", TargetTypeID: "issue",
				TargetMax: &one, Hierarchy: true},
		},
	})
	must(t, err)
	create := func(kind, title string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}, "")
		must(t, err)
		return item
	}
	link := func(relation string, parent, child workitemmodel.Record) workitemmodel.Link {
		return workitemmodel.Link{RelationID: relation, SourceID: parent.ID, TargetID: child.ID}
	}
	add := func(edge workitemmodel.Link) {
		t.Helper()
		_, err := world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, owner), project.ID, edge)
		must(t, err)
	}
	assertAbsent := func(edge workitemmodel.Link) {
		t.Helper()
		var exists bool
		must(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_links
			WHERE (tenant_id,project_id,relation_id,source_id,target_id)=($1,$2,$3,$4,$5))`,
			owner.TenantID, project.ID, edge.RelationID, edge.SourceID, edge.TargetID).Scan(&exists))
		if exists {
			t.Fatalf("failed operation left a persisted link: %+v", edge)
		}
	}
	chain := make([]workitemmodel.Record, 12)
	for i := range chain {
		chain[i] = create("issue", fmt.Sprintf("事项 %d", i))
		if i > 0 && i <= 10 {
			add(link("issue-child", chain[i-1], chain[i]))
		}
	}
	tooDeep := link("issue-child", chain[10], chain[11])
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, owner), project.ID, tooDeep)
	requireDomainError(t, err, http.StatusConflict, "record_hierarchy_too_deep")
	assertAbsent(tooDeep)

	cycle := link("issue-child", chain[10], chain[0])
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, owner), project.ID, cycle)
	requireDomainError(t, err, http.StatusConflict, "record_hierarchy_cycle")
	assertAbsent(cycle)

	hidden := create("private-parent", "受限父项")
	secondParent := link("private-child", hidden, chain[1])
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, owner), project.ID, secondParent)
	requireDomainError(t, err, http.StatusConflict, "record_hierarchy_parent_exists")
	assertAbsent(secondParent)
	add(link("issue-child", chain[0], chain[1]))

	_, err = createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "issue", Title: "两条初始父链",
		InitialLinks: []workitemmodel.CreateRecordInitialLink{
			{RelationID: "issue-child", Direction: "reverse", RecordID: chain[0].ID},
			{RelationID: "private-child", Direction: "reverse", RecordID: hidden.ID},
		},
	}, "")
	requireDomainError(t, err, http.StatusConflict, "record_hierarchy_parent_exists")
	var created int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records
		WHERE (tenant_id,project_id,title)=($1,$2,'两条初始父链')`, owner.TenantID, project.ID).Scan(&created))
	if created != 0 {
		t.Fatal("an initial-link failure did not roll back record creation")
	}

	existingTop, existingChild := create("issue", "环测试父项"), create("issue", "环测试子项")
	add(link("issue-child", existingTop, existingChild))
	for _, test := range []struct {
		title string
		code  string
		links []workitemmodel.CreateRecordInitialLink
	}{
		{"初始链超过深度", "record_hierarchy_too_deep", []workitemmodel.CreateRecordInitialLink{
			{RelationID: "issue-child", Direction: "reverse", RecordID: chain[10].ID},
		}},
		{"两条初始边成环", "record_hierarchy_cycle", []workitemmodel.CreateRecordInitialLink{
			{RelationID: "issue-child", Direction: "reverse", RecordID: existingChild.ID},
			{RelationID: "issue-child", Direction: "forward", RecordID: existingTop.ID},
		}},
	} {
		t.Run(test.title, func(t *testing.T) {
			_, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
				TypeID: "issue", Title: test.title, InitialLinks: test.links,
			}, "")
			requireDomainError(t, err, http.StatusConflict, test.code)
			must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records
				WHERE (tenant_id,project_id,title)=($1,$2,$3)`, owner.TenantID, project.ID, test.title).Scan(&created))
			if created != 0 {
				t.Fatal("an initial-link hierarchy failure left work item data behind")
			}
		})
	}
	assertReplacementLinks(t, world, owner, project.ID, existingTop.ID, "outbound", link("issue-child", existingTop, existingChild))
	assertReplacementLinks(t, world, owner, project.ID, existingTop.ID, "inbound")

	branch := create("issue", "待移动的子树")
	leaf := create("issue", "子树的叶子")
	old := link("private-child", hidden, branch)
	add(old)
	add(link("issue-child", branch, leaf))
	request := workitemmodel.ReplaceLinkInput{
		Direction: "inbound", AnchorID: branch.ID, PreviousID: hidden.ID, PreviousRelationID: "private-child",
		ReplacementID: chain[8].ID, ExpectedConfigRevision: config.Revision,
	}
	_, err = world.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, editor), project.ID, "issue-child", request, "hidden-old-parent")
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	assertReplacementLinks(t, world, owner, project.ID, branch.ID, "inbound", old)

	request.ReplacementID = chain[9].ID
	_, err = world.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, owner), project.ID, "issue-child", request, "subtree-too-deep")
	requireDomainError(t, err, http.StatusConflict, "record_hierarchy_too_deep")
	assertReplacementLinks(t, world, owner, project.ID, branch.ID, "inbound", old)

	request.ReplacementID = chain[8].ID
	want := link("issue-child", chain[8], branch)
	for range 2 {
		got, err := world.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, owner), project.ID, "issue-child", request, "move-across-relations")
		must(t, err)
		if got != want {
			t.Fatalf("cross-relation reparent returned %+v, want %+v", got, want)
		}
	}
	assertReplacementLinks(t, world, owner, project.ID, branch.ID, "inbound", want)
	assertReplacementLinks(t, world, owner, project.ID, branch.ID, "outbound", link("issue-child", branch, leaf))
	assertAbsent(old)
}
