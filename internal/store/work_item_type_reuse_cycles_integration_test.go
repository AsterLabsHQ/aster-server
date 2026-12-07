package store_test

import (
	"testing"

	"ones.local/backend/internal/store"
)

func TestWorkItemTypeReuseIndependentTypeLineagesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(actor), "类型复用链")
	must(t, err)
	create := func(name string) store.Project {
		t.Helper()
		project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(actor), store.CreateProjectInput{Name: name, SpaceID: space.ID})
		must(t, err)
		_, err = publishProjectDefinition(ctx, repo, actor, project.ID, sampleProjectDefinition())
		must(t, err)
		return project
	}
	first, second, third := create("A"), create("B"), create("C")
	reuse := func(target, source store.Project, typeID string) store.WorkItemTypeReuse {
		t.Helper()
		link, err := definitionServiceForTest(repo).CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), target.ID, store.CreateWorkItemTypeReuseInput{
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
	_, err = definitionServiceForTest(repo).CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), first.ID, store.CreateWorkItemTypeReuseInput{
		SourceProjectID: third.ID, SourceTypeID: toThird.TargetTypeID,
	})
	requireWorkItemTypeReuseError(t, err, "work_item_type_reuse_cycle")

	// Detachment ends the source lineage and makes the retained definition local.
	_, err = definitionServiceForTest(repo).DetachWorkItemTypeReuse(ctx, definitionActorForTest(actor), second.ID, firstToSecond.ID)
	must(t, err)
	returned := reuse(first, third, toThird.TargetTypeID)
	if returned.TargetTypeID == firstToSecond.TargetTypeID {
		t.Fatal("detached lineage reused a foreign project identity")
	}
}
