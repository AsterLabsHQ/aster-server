package server_test

import (
	"fmt"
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

func TestRecordHierarchyPublicationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, actor), "父子关系配置")
	must(t, err)

	project, err := world.Definition.CreateProject(ctx, definitionActorForAPITest(t, actor), configmodel.CreateProjectInput{Name: "关系发布", SpaceID: space.ID})
	must(t, err)
	one := 1
	first := configmodel.Relation{ID: "first_parent", Name: "子项", ReverseName: "父项",
		SourceTypeID: "bug", TargetTypeID: "bug", Hierarchy: true}
	second := configmodel.Relation{ID: "second_parent", Name: "候选子项", ReverseName: "候选父项",
		SourceTypeID: "bug", TargetTypeID: "bug", TargetMax: &one}
	definition := projectfixture.SampleDefinition()
	// Put the promoted relation before the demoted one. Publication must release
	// the old hierarchy slot without depending on the order of draft definitions.
	definition.Relations = []configmodel.Relation{second, first}
	publish := func() (configmodel.ProjectConfig, error) {
		input := definition
		// Draft validation normalizes the published hierarchy limit on this slice.
		input.Relations = slices.Clone(definition.Relations)
		return publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, actor), project.ID, input)
	}
	published, err := publish()
	must(t, err)
	byID := func(config configmodel.ProjectConfig, id string) configmodel.Relation {
		t.Helper()
		for _, relation := range config.Relations {
			if relation.ID == id {
				return relation
			}
		}
		t.Fatalf("configuration lacks relation %q", id)
		return configmodel.Relation{}
	}
	if got := byID(published, first.ID); !got.Hierarchy || got.TargetMax == nil || *got.TargetMax != 1 {
		t.Fatalf("published relation did not normalize its parent limit: %+v", got)
	}
	template, err := projectfixture.CaptureTemplate(ctx, world.Definition, definitionActorForAPITest(t, actor), configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "父子关系模板"})
	must(t, err)
	copyProject, err := world.Definition.CreateProject(ctx, definitionActorForAPITest(t, actor), configmodel.CreateProjectInput{Name: "模板副本", SpaceID: space.ID, TemplateID: template.ID})
	must(t, err)
	copyConfig, err := world.Definition.Config(ctx, definitionActorForAPITest(t, actor), copyProject.ID)
	must(t, err)
	if got := byID(copyConfig, first.ID); !got.Hierarchy || got.TargetMax == nil || *got.TargetMax != 1 {
		t.Fatalf("template-derived project did not retain its hierarchy rule: %+v", got)
	}
	create := func(title string) string {
		t.Helper()
		record, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title}, "")
		must(t, err)
		return record.ID
	}
	link := func(relation, parent, child string) {
		t.Helper()
		_, err := world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateLinkInput{RelationID: relation, SourceID: parent, TargetID: child})
		must(t, err)
	}
	currentParent, alternateParent, child := create("当前父项"), create("候选父项"), create("子项")
	link(first.ID, currentParent, child)
	link(second.ID, alternateParent, child)
	definition.Relations[0].Hierarchy = true
	_, err = publish()
	requireDomainError(t, err, http.StatusConflict, "record_hierarchy_parent_exists")
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, actor), project.ID)
	must(t, err)
	if config.Revision != published.Revision || byID(config, second.ID).Hierarchy || !byID(config, first.ID).Hierarchy {
		t.Fatalf("rejected publication changed the live configuration: %+v", config)
	}

	definition.Relations[1].Hierarchy = false
	_, err = publish()
	must(t, err)
	var hierarchyParent string
	err = db.QueryRowContext(ctx, `SELECT source_id FROM record_links
		WHERE (tenant_id,project_id,target_id)=($1,$2,$3) AND hierarchy`, actor.TenantID, project.ID, child).Scan(&hierarchyParent)
	must(t, err)
	if hierarchyParent != alternateParent {
		t.Fatalf("hierarchy projection retained %s instead of %s", hierarchyParent, alternateParent)
	}

	// Even direct storage writes must match the relation projection.
	_, err = db.ExecContext(ctx, `UPDATE record_links SET hierarchy=false
		WHERE (tenant_id,project_id,relation_id,target_id)=($1,$2,$3,$4)`, actor.TenantID, project.ID, second.ID, child)
	if err == nil {
		t.Fatal("database accepted a link flag inconsistent with its relation definition")
	}
	must(t, world.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.Link{RelationID: first.ID, SourceID: currentParent, TargetID: child}))

	root, middle, tip := create("循环一"), create("循环二"), create("循环三")
	link(first.ID, root, middle)
	link(first.ID, middle, tip)
	link(first.ID, tip, root)
	definition.Relations[1].Hierarchy = true
	_, err = publish()
	requireDomainError(t, err, http.StatusConflict, "record_hierarchy_cycle")
	must(t, world.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.Link{RelationID: first.ID, SourceID: tip, TargetID: root}))
	link(first.ID, tip, middle)
	_, err = publish()
	requireDomainError(t, err, http.StatusConflict, "record_hierarchy_parent_exists")
	must(t, world.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.Link{RelationID: first.ID, SourceID: tip, TargetID: middle}))

	root = create("深度根")
	for i := 1; i <= 11; i++ {
		next := create(fmt.Sprintf("深度 %d", i))
		link(first.ID, root, next)
		root = next
	}
	_, err = publish()
	requireDomainError(t, err, http.StatusConflict, "record_hierarchy_too_deep")
}
