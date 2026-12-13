package definition_test

import (
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestWorkItemTypeReuseRewritesDetailTreeDependencyOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "Reusable detail trees")
	must(t, err)
	source, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "Source", SpaceID: space.ID})
	must(t, err)
	target, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "Target", SpaceID: space.ID})
	must(t, err)
	definition := hierarchyTreeDefinition()
	definition.HierarchyTrees[0].Levels = definition.HierarchyTrees[0].Levels[:1]
	definition.Types[0].DetailFormID = "detail"
	definition.Forms = []configmodel.ProjectForm{{
		ID: "detail", Key: "detail", Name: "Issue detail", TypeID: "issue", Context: "detail",
		DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{
			ID: "related", Name: "Related", RelatedViews: []configmodel.ProjectDetailRelatedView{{
				ID: "subtree", Name: "Child issues", Mode: "tree",
				Tree: &configmodel.ProjectTreeViewSettings{TreeID: "delivery", Depth: 2},
			}},
		}}},
	}}
	published, err := publishProjectDefinition(ctx, repo, actor, source.ID, definition)
	must(t, err)
	sourceRelease, err := repo.Definition.ProjectDefinitionRelease(ctx, definitionActorForTest(actor), source.ID, published.Revision)
	must(t, err)
	if !slices.ContainsFunc(sourceRelease.Configuration.Types, func(kind configmodel.ProjectWorkItemType) bool {
		return kind.ID == "issue" && kind.DetailFormID == "detail"
	}) || len(sourceRelease.Configuration.Forms) != 1 || sourceRelease.Configuration.Forms[0].ID != "detail" {
		t.Fatalf("source publication did not bind the detail form: %+v", sourceRelease.Configuration)
	}
	link, err := repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), target.ID, configmodel.CreateWorkItemTypeReuseInput{
		SourceProjectID: source.ID, SourceTypeID: "issue",
	})
	must(t, err)
	link = runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	if link.State != "active" || link.SourceRevision != published.Revision || link.TargetTypeID == "" {
		t.Fatalf("detail tree type reuse failed: %+v", link)
	}
	draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(actor), target.ID)
	must(t, err)
	configuration := draft.Configuration
	if len(configuration.HierarchyTrees) != 1 || len(configuration.Forms) != 1 || len(configuration.Relations) != 1 || len(configuration.Types) != 1 {
		t.Fatalf("unexpected dependencies for the reused form: %+v", configuration)
	}
	tree, relation := configuration.HierarchyTrees[0], configuration.Relations[0]
	form := configuration.Forms[0]
	view := form.DetailLayout.Tabs[0].RelatedViews[0]
	if tree.ID == "delivery" || relation.ID == "sub-issue" || tree.RootTypeID != link.TargetTypeID || len(tree.Levels) != 1 ||
		tree.Levels[0].TypeID != link.TargetTypeID || tree.Levels[0].RelationID != relation.ID || view.Tree == nil || view.Tree.TreeID != tree.ID ||
		form.TypeID != link.TargetTypeID || configuration.Types[0].DetailFormID != form.ID {
		t.Fatalf("detail form did not use the target-scoped tree and relation: tree=%+v relation=%+v view=%+v", tree, relation, view)
	}
}
