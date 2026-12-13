package definition_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestBusinessLineFormDefaultsInProjectPreviewOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "业务线表单空间")
	must(t, err)
	draft := configmodel.ProjectDefinition{}
	draft.Types = []configmodel.ProjectWorkItemType{{ID: "ticket", Key: "ticket", Name: "交付事项",
		BusinessLineForm: &configmodel.ProjectBusinessLineForm{CreateMode: "required", DefaultRoutingKey: "default-delivery"}}}
	release := publishDefinitionTemplate(t, repo, actor, space.ID, draft)
	input := configmodel.CreateProjectInput{Name: "使用业务线默认配置", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision}
	preview := func(wantIDs []string, wantIssue string) configmodel.ProjectCreationPreview {
		t.Helper()
		result, err := repo.Definition.PreviewProjectCreation(ctx, definitionActorForTest(actor), input)
		must(t, err)
		dependency := result.Dependencies.BusinessLineRouting
		if !result.CanCreate || len(result.PreviewHash) != 64 || dependency == nil || len(dependency.Bindings) != 1 ||
			dependency.Bindings[0].Key != "default-delivery" || !slices.Equal(dependency.Bindings[0].BusinessLineIDs, wantIDs) {
			t.Fatalf("unexpected business line form dependencies: %+v / %+v", result, dependency)
		}
		var advisories []string
		for _, issue := range result.Issues {
			advisories = append(advisories, issue.Code)
		}
		if (wantIssue != "" && !slices.Equal(advisories, []string{wantIssue})) || (wantIssue == "" && len(advisories) != 0) {
			t.Fatalf("wanted advisory %q, got %v", wantIssue, advisories)
		}
		return result
	}
	unmapped := preview(nil, "project_creation_business_line_routing_unmapped")
	lines := []definitionmodel.BusinessLineDefinition{
		{ID: "parent", Name: "停用父级"},
		{ID: "old", Name: "不应成为默认", ParentID: "parent", Active: true, RoutingKey: "default-delivery"},
		{ID: "customer", Name: "客户交付", Active: true, RoutingKey: "default-delivery"},
		{ID: "content", Name: "内容交付", Active: true, RoutingKey: "default-delivery"},
	}
	directory, err := repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(actor), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Items: lines})
	must(t, err)
	before := preview([]string{"content", "customer"}, "project_creation_business_line_default_ambiguous")
	if before.Dependencies.BusinessLineRouting.DirectoryRevision != directory.Revision || before.PreviewHash == unmapped.PreviewHash {
		t.Fatal("preview did not advance with the workspace directory")
	}
	lines[2].Active = false
	_, err = repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(actor), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Revision: directory.Revision, Items: lines})
	must(t, err)
	resolved := preview([]string{"content"}, "")
	if resolved.PreviewHash == before.PreviewHash {
		t.Fatal("replacing the default did not affect the project confirmation hash")
	}
	input.PreviewHash = before.PreviewHash
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(actor), input)
	requireDomainError(t, err, http.StatusConflict, "stale_project_creation_preview")
}
