package definition_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectPermissionPreviewLiveGrantsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	viewer, err := repo.Identity.CreateTenantMember(ctx, testSubject(owner), owner.RequestID, identityfixture.CreateTenantMemberInput{
		Kind: identityfixture.MemberKindHuman, Name: "权限预览观察者", Login: "permission-preview-viewer",
	})
	must(t, err)
	team, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(owner), owner.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "预览项目组", MemberIDs: []string{"zhou", "lin", viewer.ID},
	})
	must(t, err)
	quality, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(owner), owner.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "预览质量组", MemberIDs: []string{"zhou"},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "权限预览空间")
	must(t, err)
	definitions := projectfixture.SampleDefinition()
	definitions.Revision = 1
	kind := &definitions.Types[0]
	kind.Visibility = "participants"
	kind.ReadGroupIDs = []string{team.ID}
	kind.ActionPolicy = &configmodel.WorkItemActionPolicy{
		Create: &configmodel.WorkItemActionRule{GroupIDs: []string{quality.ID}}, Update: &configmodel.WorkItemActionRule{Assignees: true},
		Transition: &configmodel.WorkItemActionRule{RoleIDs: []string{"qa"}}, Archive: &configmodel.WorkItemActionRule{RoleIDs: []string{"qa"}},
		Restore: &configmodel.WorkItemActionRule{RoleIDs: []string{"qa"}},
	}
	kind.FieldBindings[0].WriteGroupIDs = []string{quality.ID}
	kind.FieldBindings[1].ReadRoleIDs = []string{"qa"}
	kind.FieldBindings[1].WriteRoleIDs = []string{"qa"}
	release := publishDefinitionTemplate(t, repo, owner, space.ID, definitions)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "权限预览项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	for _, memberID := range []string{"zhou", "lin", "chen"} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, memberID, "editor")
		must(t, err)
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, viewer.ID, "viewer")
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	config.Modules = []configmodel.Module{
		{ID: "triage", TypeID: "bug", Name: "缺陷分流"},
		{ID: "quality", TypeID: "bug", Name: "质量复核", VisibleGroupIDs: []string{quality.ID}},
		{ID: "hidden", TypeID: "bug", Name: "已隐藏模块", Hidden: true},
		{ID: "other", TypeID: "requirement", Name: "其他类型"},
	}
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(owner), project.ID, projectContent(config))
	must(t, err)
	const confidentialValue = "confidential-preview-evidence"
	item, err := repo.WorkItems.CreateRecord(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "待复核缺陷", AssigneeIDs: []string{"zhou", "lin", "chen"},
		RoleAssignments: map[string][]string{"qa": {"zhou"}}, Values: map[string]json.RawMessage{"evidence": json.RawMessage("\"" + confidentialValue + "\"")},
	}, "")
	must(t, err)
	request := definitionfixture.ProjectPermissionPreviewInput{MemberID: "zhou", TypeID: "bug", RecordID: item.ID}
	preview := func(memberID string) definitionfixture.ProjectPermissionPreview {
		t.Helper()
		input := request
		input.MemberID = memberID
		result, err := repo.Definition.PreviewProjectPermissions(ctx, definitionActorForTest(owner), project.ID, input)
		must(t, err)
		if result.ConfigRevision != config.Revision || result.MemberID != memberID || result.TypeID != "bug" || result.RecordID != item.ID ||
			result.Record == nil || len(result.Modules) != 3 || len(result.Record.Fields) != 2 {
			t.Fatalf("unexpected permission response: %+v", result)
		}
		encoded, err := json.Marshal(result)
		must(t, err)
		if bytes.Contains(encoded, []byte(confidentialValue)) || bytes.Contains(encoded, []byte(item.Title)) {
			t.Fatal("permission preview exposed work item data")
		}
		return result
	}
	check := func(decision definitionfixture.ProjectPermissionDecision, want string) {
		t.Helper()
		if decision.Allowed != (want == "") || decision.Reason != want {
			t.Fatalf("permission decision = %+v, expected reason %q", decision, want)
		}
	}
	member := func(id string) testworld.Actor { return testworld.Actor{TenantID: owner.TenantID, MemberID: id} }
	before := countPermissionGroupWriteEffects(t, db, owner.TenantID, project.ID)
	qa := preview("zhou")
	if qa.ProjectRole != "editor" || !qa.Modules[0].Visible || !qa.Modules[1].Visible || qa.Modules[2].Visible || qa.Modules[2].Reason != "module_hidden" {
		t.Fatalf("unexpected navigation visibility: %+v", qa)
	}
	for _, decision := range []definitionfixture.ProjectPermissionDecision{qa.Create, qa.Record.Read, qa.Record.Update, qa.Record.Transition} {
		check(decision, "")
	}
	check(qa.Record.Archive, "record_lifecycle_topology_authority_required")
	check(qa.Record.Restore, "record_not_archived")
	for _, field := range qa.Record.Fields {
		if !field.Readable || !field.Writable || field.ReadReason != "" || field.WriteReason != "" {
			t.Fatalf("assigned QA should read and write: %+v", field)
		}
	}

	contributor := preview("lin")
	check(contributor.Create, "record_action_forbidden")
	check(contributor.Record.Read, "")
	check(contributor.Record.Update, "")
	check(contributor.Record.Transition, "record_action_forbidden")
	check(contributor.Record.Archive, "record_action_forbidden")
	if !contributor.Modules[0].Visible || contributor.Modules[1].Visible || contributor.Modules[1].Reason != "module_group_required" || contributor.Modules[2].Visible {
		t.Fatalf("restricted modules were not filtered: %+v", contributor.Modules)
	}
	publicField, secretField := contributor.Record.Fields[0], contributor.Record.Fields[1]
	if !publicField.Readable || publicField.Writable || publicField.WriteReason != "field_write_forbidden" ||
		secretField.Readable || secretField.Writable || secretField.ReadReason != "field_read_forbidden" {
		t.Fatalf("field decisions did not reflect separate read and write grants: %+v", contributor.Record.Fields)
	}

	outsideGroup := preview("chen")
	check(outsideGroup.Create, "record_type_access_forbidden")
	check(outsideGroup.Record.Read, "record_type_access_forbidden")
	if slices.ContainsFunc(outsideGroup.Modules, func(module definitionfixture.ProjectPermissionModule) bool { return module.Visible }) {
		t.Fatalf("type restriction must hide every module: %+v", outsideGroup.Modules)
	}
	observer := preview(viewer.ID)
	check(observer.Create, "project_read_only")
	check(observer.Record.Read, "record_participation_required")
	check(preview(owner.MemberID).Record.Read, "")
	if countPermissionGroupWriteEffects(t, db, owner.TenantID, project.ID) != before {
		t.Fatal("permission preview mutated project records, audit or outbox")
	}
	_, err = repo.WorkItems.CreateRecordForm(ctx, workItemActor(member("lin")), project.ID, "bug")
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = repo.WorkItems.Record(ctx, workItemActor(member("chen")), project.ID, item.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	view, err := repo.WorkItems.Record(ctx, workItemActor(member("lin")), project.ID, item.ID)
	must(t, err)
	if _, exists := view.Values["evidence"]; exists {
		t.Fatal("working record projection showed a field denied by preview")
	}
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(member("lin")), project.ID, item.ID, workitemtx.UpdateRecordTxInput{
		Revision: item.Revision, Values: map[string]json.RawMessage{"priority": json.RawMessage("\"normal\"")},
	})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	_, err = repo.Definition.PreviewProjectPermissions(ctx, definitionActorForTest(member("lin")), project.ID, request)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	app := installConfigurationTestApp(t, repo, owner, "项目权限预览应用")
	_, err = repo.Definition.PreviewProjectPermissions(ctx, definitionActorForTest(app), project.ID, request)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	foreign := foreignDefinitionAdmin(t, repo)
	_, err = repo.Definition.PreviewProjectPermissions(ctx, definitionActorForTest(owner), project.ID, definitionfixture.ProjectPermissionPreviewInput{MemberID: foreign.MemberID, TypeID: "bug"})
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = repo.Definition.PreviewProjectPermissions(ctx, definitionActorForTest(owner), project.ID, definitionfixture.ProjectPermissionPreviewInput{MemberID: "zhou", TypeID: "bug", RecordID: "shot-010"})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = repo.Definition.PreviewProjectPermissions(ctx, definitionActorForTest(owner), project.ID, definitionfixture.ProjectPermissionPreviewInput{MemberID: "zhou", TypeID: "requirement", RecordID: item.ID})
	requireDomainError(t, err, http.StatusBadRequest, "permission_preview_type_mismatch")

	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(member("zhou")), project.ID, item.ID, lifecycleFixtureRevision(t, repo, member("zhou"), project.ID, item.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "record_lifecycle_topology_authority_required")
	item, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(owner), project.ID, item.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, item.ID), true)
	must(t, err)
	archived := preview("zhou")
	check(archived.Record.Read, "")
	check(archived.Record.Update, "record_archived")
	check(archived.Record.Archive, "record_archived")
	check(archived.Record.Restore, "")
	item, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(member("zhou")), project.ID, item.ID, lifecycleFixtureRevision(t, repo, member("zhou"), project.ID, item.ID), false)
	must(t, err)
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(owner), owner.RequestID, team.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: team.Name, Revision: team.Revision, Active: true, MemberIDs: []string{"zhou", viewer.ID},
	})
	must(t, err)
	check(preview("lin").Record.Read, "record_type_access_forbidden")
	item, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(owner), project.ID, item.ID, workitemtx.UpdateRecordTxInput{
		Revision: item.Revision, AssigneeIDs: []string{"zhou", "chen"},
	})
	must(t, err)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForTest(owner), project.ID, "lin"))
	check(preview("lin").Record.Read, "project_membership_required")
	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(owner), owner.RequestID, viewer.ID, false)
	must(t, err)
	check(preview(viewer.ID).Record.Read, "member_disabled")
}
