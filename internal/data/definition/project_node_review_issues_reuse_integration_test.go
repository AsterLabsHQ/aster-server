package definition_test

import (
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func portableReviewIssueConfiguration() configmodel.ProjectDefinition {
	config := projectfixture.ReviewElementDefinition()
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "issue", Key: "issue", Name: "Issue"})
	config.Relations = append(config.Relations, configmodel.Relation{
		ID: "tracks", Name: "Issues", ReverseName: "Review", SourceTypeID: "requirement", TargetTypeID: "issue",
	})
	node := &config.Workflows[0].NodeFlow.Nodes[0]
	node.PlanDeliverables = nil
	node.Issues = &configmodel.ProjectNodeReviewIssues{TypeID: "issue", RelationID: "tracks"}
	return config
}

func TestProjectNodeReviewIssueTypeReuseOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "Review issue reuse")
	must(t, err)
	source, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "Source of review settings", SpaceID: space.ID})
	must(t, err)
	target, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "Target of review settings", SpaceID: space.ID})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, admin, source.ID, portableReviewIssueConfiguration())
	must(t, err)
	link, err := repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(admin), target.ID, configmodel.CreateWorkItemTypeReuseInput{
		SourceProjectID: source.ID, SourceTypeID: "requirement",
	})
	must(t, err)
	link = runWorkItemTypeReuse(t, ctx, db, repo, admin, target.ID, link.ID)
	if link.State != "active" || link.TargetTypeID == "" {
		t.Fatalf("review issue configuration did not sync: %+v", link)
	}
	readDefinition := func() configmodel.ProjectDefinition {
		t.Helper()
		draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(admin), target.ID)
		must(t, err)
		return draft.Configuration
	}
	local := readDefinition()
	issues := local.Workflows[0].NodeFlow.Nodes[0].Issues
	if issues == nil || issues.TypeID == "issue" || issues.RelationID == "tracks" || !slices.ContainsFunc(local.Relations, func(relation configmodel.Relation) bool {
		return relation.ID == issues.RelationID && relation.SourceTypeID == link.TargetTypeID && relation.TargetTypeID == issues.TypeID
	}) {
		t.Fatalf("issue targets and relationship endpoints were not remapped: %+v", local)
	}
	parent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), target.ID, workitemmodel.CreateWorkItemInput{TypeID: link.TargetTypeID, Title: "Imported review",
		RoleAssignments: map[string][]string{local.Roles[0].ID: {admin.MemberID}}}, "")
	must(t, err)
	issue, err := repo.Reviews.RaiseRecordReviewIssue(ctx, reviewmodel.Actor{Subject: testSubject(admin)}, target.ID, parent.ID, "review", reviewmodel.RaiseRecordReviewIssueInput{
		Title:    "Retained after source removes the option",
		Revision: reviewIssueNodeRevision(t, repo, admin, target.ID, parent.ID), Attempt: 1,
	})
	must(t, err)
	release, err := editProjectDefinition(ctx, repo, admin, source.ID, func(config *configmodel.ProjectDefinition) {
		config.Workflows[0].NodeFlow.Nodes[0].Issues = nil
	})
	must(t, err)
	link = runWorkItemTypeReuse(t, ctx, db, repo, admin, target.ID, link.ID)
	local = readDefinition()
	if link.State != "active" || link.SourceRevision != release.Revision || local.Workflows[0].NodeFlow.Nodes[0].Issues != nil {
		t.Fatalf("removal of issue config could not sync: %+v", link)
	}
	if !slices.ContainsFunc(local.Types, func(kind configmodel.ProjectWorkItemType) bool { return kind.ID == issues.TypeID }) ||
		!slices.ContainsFunc(local.Relations, func(relation configmodel.Relation) bool { return relation.ID == issues.RelationID }) {
		t.Fatalf("synchronization dropped type or relation used by old issues: %+v", local)
	}
	read, err := repo.WorkItems.Record(ctx, workItemActor(admin), target.ID, issue.Issue.RecordID)
	must(t, err)
	if read.TypeID != issues.TypeID || read.Title != issue.Issue.Title {
		t.Fatalf("synchronization changed a historical issue: %+v", read)
	}
}

func reviewIssueNodeRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string) workitemmodel.RecordNodeRevision {
	t.Helper()
	flow, err := world.Nodes.RecordNodeFlow(t.Context(), workItemActor(actor), projectID, recordID)
	must(t, err)
	for _, node := range flow.Nodes {
		if node.NodeID == "review" {
			return node.RaiseReviewIssueRevision
		}
	}
	t.Fatalf("review node missing for %s", recordID)
	return ""
}
