package store_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/identityfixture"
)

func exerciseProjectPermissionPreview(t *testing.T, db *sql.DB, repo *store.Store, owner store.Principal) {
	t.Helper()
	ctx := t.Context()
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	viewer, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.CreateTenantMemberInput{
		Kind: identityfixture.MemberKindHuman, Name: "权限预览观察者", Issuer: "https://identity.example.test/ones", Subject: "permission-preview-viewer",
	})
	must(t, err)
	team, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "预览项目组", MemberIDs: []string{"zhou", "lin", viewer.ID},
	})
	must(t, err)
	quality, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "预览质量组", MemberIDs: []string{"zhou"},
	})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "权限预览空间")
	must(t, err)
	definitions := sampleProjectDefinition()
	definitions.Revision = 1
	kind := &definitions.Types[0]
	kind.Visibility = "participants"
	kind.ReadGroupIDs = []string{team.ID}
	kind.ActionPolicy = &store.WorkItemActionPolicy{
		Create: &store.WorkItemActionRule{GroupIDs: []string{quality.ID}}, Update: &store.WorkItemActionRule{Assignees: true},
		Transition: &store.WorkItemActionRule{RoleIDs: []string{"qa"}}, Archive: &store.WorkItemActionRule{RoleIDs: []string{"qa"}},
		Restore: &store.WorkItemActionRule{RoleIDs: []string{"qa"}},
	}
	kind.FieldBindings[0].WriteGroupIDs = []string{quality.ID}
	kind.FieldBindings[1].ReadRoleIDs = []string{"qa"}
	kind.FieldBindings[1].WriteRoleIDs = []string{"qa"}
	release := publishDefinitionFixture(t, repo, owner, space.ID, definitions)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: "权限预览项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, memberID := range []string{"zhou", "lin", "chen"} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, memberID, "editor")
		must(t, err)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, viewer.ID, "viewer")
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	config.Modules = []store.Module{
		{ID: "triage", TypeID: "bug", Name: "缺陷分流"},
		{ID: "quality", TypeID: "bug", Name: "质量复核", VisibleGroupIDs: []string{quality.ID}},
		{ID: "hidden", TypeID: "bug", Name: "已隐藏模块", Hidden: true},
		{ID: "other", TypeID: "requirement", Name: "其他类型"},
	}
	config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(owner), project.ID, projectContent(config))
	must(t, err)
	const confidentialValue = "confidential-preview-evidence"
	item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
		TypeID: "bug", Title: "待复核缺陷", AssigneeIDs: []string{"zhou", "lin", "chen"},
		RoleAssignments: map[string][]string{"qa": {"zhou"}}, Values: map[string]json.RawMessage{"evidence": json.RawMessage("\"" + confidentialValue + "\"")},
	}, "")
	must(t, err)
	request := definitionfixture.ProjectPermissionPreviewInput{MemberID: "zhou", TypeID: "bug", RecordID: item.ID}
	preview := func(memberID string) definitionfixture.ProjectPermissionPreview {
		t.Helper()
		input := request
		input.MemberID = memberID
		result, err := definitionServiceForTest(repo).PreviewProjectPermissions(ctx, definitionActorForTest(owner), project.ID, input)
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
	member := func(id string) store.Principal { return store.Principal{TenantID: owner.TenantID, MemberID: id} }
	before := actionPolicyCounts(t, db, owner.TenantID, project.ID)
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
	if actionPolicyCounts(t, db, owner.TenantID, project.ID) != before {
		t.Fatal("permission preview mutated project records, audit or outbox")
	}
	_, err = readWorkItemCreateRecordForm(repo, ctx, member("lin"), project.ID, "bug")
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = readWorkItemRecord(repo, ctx, member("chen"), project.ID, item.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	view, err := readWorkItemRecord(repo, ctx, member("lin"), project.ID, item.ID)
	must(t, err)
	if _, exists := view.Values["evidence"]; exists {
		t.Fatal("working record projection showed a field denied by preview")
	}
	_, err = updateRecordForTest(repo, ctx, member("lin"), project.ID, item.ID, store.UpdateRecordInput{
		Revision: item.Revision, Values: map[string]json.RawMessage{"priority": json.RawMessage("\"normal\"")},
	})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	_, err = definitionServiceForTest(repo).PreviewProjectPermissions(ctx, definitionActorForTest(member("lin")), project.ID, request)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	app := installConfigurationTestApp(t, repo, owner, "项目权限预览应用")
	_, err = definitionServiceForTest(repo).PreviewProjectPermissions(ctx, definitionActorForTest(app), project.ID, request)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	foreign := otherTenantAdmin(t, db)
	_, err = definitionServiceForTest(repo).PreviewProjectPermissions(ctx, definitionActorForTest(owner), project.ID, definitionfixture.ProjectPermissionPreviewInput{MemberID: foreign.MemberID, TypeID: "bug"})
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = definitionServiceForTest(repo).PreviewProjectPermissions(ctx, definitionActorForTest(owner), project.ID, definitionfixture.ProjectPermissionPreviewInput{MemberID: "zhou", TypeID: "bug", RecordID: "shot-010"})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = definitionServiceForTest(repo).PreviewProjectPermissions(ctx, definitionActorForTest(owner), project.ID, definitionfixture.ProjectPermissionPreviewInput{MemberID: "zhou", TypeID: "requirement", RecordID: item.ID})
	requireDomainError(t, err, http.StatusBadRequest, "permission_preview_type_mismatch")

	_, err = setWorkItemArchived(repo, ctx, member("zhou"), project.ID, item.ID, lifecycleFixtureRevision(t, repo, member("zhou"), project.ID, item.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "record_lifecycle_topology_authority_required")
	item, err = setWorkItemArchived(repo, ctx, owner, project.ID, item.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, item.ID), true)
	must(t, err)
	archived := preview("zhou")
	check(archived.Record.Read, "")
	check(archived.Record.Update, "record_archived")
	check(archived.Record.Archive, "record_archived")
	check(archived.Record.Restore, "")
	item, err = setWorkItemArchived(repo, ctx, member("zhou"), project.ID, item.ID, lifecycleFixtureRevision(t, repo, member("zhou"), project.ID, item.ID), false)
	must(t, err)
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, team.ID, store.UpdateTenantPermissionGroupInput{
		Name: team.Name, Revision: team.Revision, Active: true, MemberIDs: []string{"zhou", viewer.ID},
	})
	must(t, err)
	check(preview("lin").Record.Read, "record_type_access_forbidden")
	item, err = updateRecordForTest(repo, ctx, owner, project.ID, item.ID, store.UpdateRecordInput{
		Revision: item.Revision, AssigneeIDs: []string{"zhou", "chen"},
	})
	must(t, err)
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(owner), project.ID, "lin"))
	check(preview("lin").Record.Read, "project_membership_required")
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(owner), owner.RequestID, viewer.ID, false)
	must(t, err)
	check(preview(viewer.ID).Record.Read, "member_disabled")
}
