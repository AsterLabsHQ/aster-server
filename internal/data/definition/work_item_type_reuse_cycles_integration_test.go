package definition_test

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestWorkItemTypeReuseIndependentTypeLineagesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "类型复用链")
	must(t, err)
	create := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID})
		must(t, err)
		_, err = publishProjectDefinition(ctx, repo, actor, project.ID, projectfixture.SampleDefinition())
		must(t, err)
		return project
	}
	first, second, third := create("A"), create("B"), create("C")
	reuse := func(target, source definitionmodel.Project, typeID string) configmodel.WorkItemTypeReuse {
		t.Helper()
		link, err := repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), target.ID, configmodel.CreateWorkItemTypeReuseInput{
			SourceProjectID: source.ID, SourceTypeID: typeID,
		})
		must(t, err)
		for range 6 {
			link = runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
			if link.TargetTypeID != "" {
				break
			}
		}
		if link.State != "active" || link.TargetTypeID == "" {
			t.Fatalf("type reuse did not synchronize: %+v", link)
		}
		return link
	}

	// Both projects retain independent ownership of their original bug type.
	// A project-level graph would incorrectly reject the second request.
	firstToSecond := reuse(second, first, "bug")
	secondToFirst := reuse(first, second, "bug")
	if firstToSecond.TargetTypeID == secondToFirst.TargetTypeID {
		t.Fatal("independently reused types shared an identity")
	}
	toThird := reuse(third, second, firstToSecond.TargetTypeID)
	_, err = repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), first.ID, configmodel.CreateWorkItemTypeReuseInput{
		SourceProjectID: third.ID, SourceTypeID: toThird.TargetTypeID,
	})
	requireWorkItemTypeReuseError(t, err, "work_item_type_reuse_cycle")

	// Detachment ends the source lineage and makes the retained definition local.
	_, err = repo.Definition.DetachWorkItemTypeReuse(ctx, definitionActorForTest(actor), second.ID, firstToSecond.ID)
	must(t, err)
	returned := reuse(first, third, toThird.TargetTypeID)
	if returned.TargetTypeID == firstToSecond.TargetTypeID {
		t.Fatal("detached lineage reused a foreign project identity")
	}
}
