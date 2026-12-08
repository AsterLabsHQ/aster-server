package store_test

import (
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/reviewfixture"
)

func portableReviewIssueConfiguration() store.ProjectDefinition {
	config := reviewElementConfiguration()
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "issue", Key: "issue", Name: "Issue"})
	config.Relations = append(config.Relations, store.Relation{
		ID: "tracks", Name: "Issues", ReverseName: "Review", SourceTypeID: "requirement", TargetTypeID: "issue",
	})
	node := &config.Workflows[0].NodeFlow.Nodes[0]
	node.PlanDeliverables = nil
	node.Issues = &store.ProjectNodeReviewIssues{TypeID: "issue", RelationID: "tracks"}
	return config
}

func TestProjectNodeReviewIssueTypeReuseOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "Review issue reuse")
	must(t, err)
	source, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{Name: "Source of review settings", SpaceID: space.ID})
	must(t, err)
	target, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{Name: "Target of review settings", SpaceID: space.ID})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, admin, source.ID, portableReviewIssueConfiguration())
	must(t, err)
	link, err := definitionServiceForTest(repo).CreateWorkItemTypeReuse(ctx, definitionActorForTest(admin), target.ID, store.CreateWorkItemTypeReuseInput{
		SourceProjectID: source.ID, SourceTypeID: "requirement",
	})
	must(t, err)
	link = runWorkItemTypeReuse(t, ctx, db, repo, admin, target.ID, link.ID)
	if link.State != "active" || link.TargetTypeID == "" {
		t.Fatalf("review issue configuration did not sync: %+v", link)
	}
	readDefinition := func() store.ProjectDefinition {
		t.Helper()
		draft, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(admin), target.ID)
		must(t, err)
		return draft.Configuration
	}
	local := readDefinition()
	issues := local.Workflows[0].NodeFlow.Nodes[0].Issues
	if issues == nil || issues.TypeID == "issue" || issues.RelationID == "tracks" || !slices.ContainsFunc(local.Relations, func(relation store.Relation) bool {
		return relation.ID == issues.RelationID && relation.SourceTypeID == link.TargetTypeID && relation.TargetTypeID == issues.TypeID
	}) {
		t.Fatalf("issue targets and relationship endpoints were not remapped: %+v", local)
	}
	parent, err := createRecordForTest(repo, ctx, admin, target.ID, store.CreateRecordInput{TypeID: link.TargetTypeID, Title: "Imported review",
		RoleAssignments: map[string][]string{local.Roles[0].ID: {admin.MemberID}}}, "")
	must(t, err)
	issue, err := store.ReviewForTest(repo).RaiseRecordReviewIssue(ctx, admin, target.ID, parent.ID, "review", reviewfixture.RaiseRecordReviewIssueInput{
		Title:    "Retained after source removes the option",
		Revision: reviewNodeFixture(t, repo, admin, target.ID, parent.ID, "review").RaiseReviewIssueRevision, Attempt: 1,
	})
	must(t, err)
	release, err := editProjectDefinition(ctx, repo, admin, source.ID, func(config *store.ProjectDefinition) {
		config.Workflows[0].NodeFlow.Nodes[0].Issues = nil
	})
	must(t, err)
	link = runWorkItemTypeReuse(t, ctx, db, repo, admin, target.ID, link.ID)
	local = readDefinition()
	if link.State != "active" || link.SourceRevision != release.Revision || local.Workflows[0].NodeFlow.Nodes[0].Issues != nil {
		t.Fatalf("removal of issue config could not sync: %+v", link)
	}
	if !slices.ContainsFunc(local.Types, func(kind store.ProjectWorkItemType) bool { return kind.ID == issues.TypeID }) ||
		!slices.ContainsFunc(local.Relations, func(relation store.Relation) bool { return relation.ID == issues.RelationID }) {
		t.Fatalf("synchronization dropped type or relation used by old issues: %+v", local)
	}
	read, err := readWorkItemRecord(repo, ctx, admin, target.ID, issue.Issue.RecordID)
	must(t, err)
	if read.TypeID != issues.TypeID || read.Title != issue.Issue.Title {
		t.Fatalf("synchronization changed a historical issue: %+v", read)
	}
}
