package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectGroupMappingsSurvivePublishedDefinitionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	must(t, repo.GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	sourceMember := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	targetMember := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	source, err := repo.CreateTenantPermissionGroup(ctx, owner, store.CreateTenantPermissionGroupInput{
		Name: "原权限组", MemberIDs: []string{sourceMember.MemberID},
	})
	must(t, err)
	target, err := repo.CreateTenantPermissionGroup(ctx, owner, store.CreateTenantPermissionGroupInput{
		Name: "项目目标权限组", MemberIDs: []string{targetMember.MemberID},
	})
	must(t, err)
	space, err := repo.CreateSpace(ctx, owner, "映射的版本和运行权限")
	must(t, err)
	newDefinition := func(revision int64, statusLabel string, includeRetired bool) store.SpaceConfiguration {
		group := []string{source.ID}
		budgetFields := []store.SpaceFieldBinding{{FieldID: "amount", ReadGroupIDs: group, WriteGroupIDs: group}}
		if includeRetired {
			budgetFields = append(budgetFields, store.SpaceFieldBinding{FieldID: "old-amount", ReadGroupIDs: group, WriteGroupIDs: group})
		}
		return store.SpaceConfiguration{Revision: revision,
			Types: []store.SpaceType{
				{ID: "restricted", Key: "restricted", Name: "受限事项", ReadGroupIDs: group, WorkflowIDs: []string{"review"}, DefaultWorkflowID: "review"},
				{ID: "budget", Key: "budget", Name: "预算", FieldBindings: budgetFields},
				{ID: "guarded", Key: "guarded", Name: "受限操作", ActionPolicy: &store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{GroupIDs: group}}},
			},
			Fields: []store.SpaceField{
				{ID: "amount", Key: "amount", Name: "金额", Kind: "number"},
				{ID: "old-amount", Key: "old-amount", Name: "历史金额", Kind: "number"},
			},
			Workflows: []store.SpaceWorkflow{{ID: "review", Key: "review", Name: "复核流程", InitialStatusID: "open",
				Statuses:    []store.WorkflowStatus{{ID: "open", Name: statusLabel, Category: "todo"}, {ID: "closed", Name: "通过", Category: "done"}},
				Transitions: []store.SpaceWorkflowTransition{{From: "open", To: "closed"}},
			}},
		}
	}
	const labelOne, labelTwo = "第一版待复核", "第二版待复核"
	firstDefinition := newDefinition(1, labelOne, true)
	firstSpace := publishAccessPolicyRelease(t, repo, owner, space.ID, firstDefinition)
	template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "独立权限模板", SpaceID: space.ID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	const moduleID, moduleOne, moduleTwo = "budget-entry", "预算入口一", "预算入口二"
	modules := []store.Module{{ID: moduleID, TypeID: "budget", Name: moduleOne, VisibleGroupIDs: []string{source.ID}}}
	firstDraft, err := repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, SpaceConfiguration: &firstDefinition, Modules: &modules,
	})
	must(t, err)
	firstTemplate, err := repo.PublishTemplateDraft(ctx, owner, template.ID, firstDraft.DraftRevision)
	must(t, err)
	create := func(input store.CreateProjectInput) store.Project {
		t.Helper()
		input.SpaceID = space.ID
		preview, err := repo.PreviewProjectCreation(ctx, owner, input)
		must(t, err)
		if !preview.CanCreate || preview.PreviewHash == "" {
			t.Fatalf("expected a usable case fixture: %+v", preview)
		}
		input.PreviewHash = preview.PreviewHash
		project, err := repo.CreateProject(ctx, owner, input)
		must(t, err)
		for _, actor := range []store.Principal{sourceMember, targetMember} {
			_, err := repo.SetProjectMember(ctx, owner, project.ID, actor.MemberID, "editor")
			must(t, err)
		}
		return project
	}
	mapping := map[string]string{source.ID: target.ID}
	direct := create(store.CreateProjectInput{Name: "映射的空间版本项目", SpaceReleaseRevision: firstSpace.Revision, GroupMappings: mapping})
	templated := create(store.CreateProjectInput{Name: "映射的独立模板项目", TemplateID: template.ID, TemplateRevision: firstTemplate.Revision, GroupMappings: mapping})
	sibling := create(store.CreateProjectInput{Name: "沿用原组的项目", TemplateID: template.ID, TemplateRevision: firstTemplate.Revision})
	type records struct{ restricted, budget, guarded store.Record }
	seed := func(project store.Project) records {
		t.Helper()
		typeRecord := func(kind string, values map[string]json.RawMessage) store.Record {
			t.Helper()
			record, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{TypeID: kind, Title: "初始记录", Values: values}, "")
			must(t, err)
			return record
		}
		return records{typeRecord("restricted", nil), typeRecord("budget", map[string]json.RawMessage{
			"amount": json.RawMessage(`10`), "old-amount": json.RawMessage(`8`),
		}), typeRecord("guarded", nil)}
	}
	directRecords, templateRecords, siblingRecords := seed(direct), seed(templated), seed(sibling)
	check := func(project store.Project, initial records, allowed, denied store.Principal, next string) {
		t.Helper()
		old, err := repo.Record(ctx, allowed, project.ID, initial.restricted.ID)
		must(t, err)
		if old.Workflow == nil || old.Workflow.Statuses[0].Name != labelOne || old.SpaceReleaseRevision != initial.restricted.SpaceReleaseRevision ||
			!sameMappingTestTemplatePin(old.DefinitionSource, initial.restricted.DefinitionSource) {
			t.Fatalf("old workflow pin changed for %s: %+v", project.Name, old)
		}
		_, err = repo.Record(ctx, denied, project.ID, old.ID)
		requireStatus(t, err, http.StatusNotFound)
		budget, err := repo.Record(ctx, allowed, project.ID, initial.budget.ID)
		must(t, err)
		if string(budget.Values["old-amount"]) != "8" {
			t.Fatalf("mapped pinned field became unreadable in %s: %+v", project.Name, budget)
		}
		visible, err := repo.Record(ctx, denied, project.ID, budget.ID)
		must(t, err)
		if len(visible.Values["amount"]) != 0 || len(visible.Values["old-amount"]) != 0 {
			t.Fatalf("unauthorized input group saw current or retired values in %s: %+v", project.Name, visible.Values)
		}
		edit := store.UpdateRecordInput{Revision: budget.Revision, Values: map[string]json.RawMessage{"amount": json.RawMessage(next)}}
		_, err = repo.UpdateRecord(ctx, denied, project.ID, budget.ID, edit)
		requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
		updated, err := repo.UpdateRecord(ctx, allowed, project.ID, budget.ID, edit)
		must(t, err)
		if string(updated.Values["amount"]) != next {
			t.Fatalf("mapped field write did not persist %q: %+v", next, updated.Values)
		}
		guarded, err := repo.Record(ctx, denied, project.ID, initial.guarded.ID)
		must(t, err)
		title := "经映射组更新 " + next
		action := store.UpdateRecordInput{Revision: guarded.Revision, Title: &title}
		_, err = repo.UpdateRecord(ctx, denied, project.ID, guarded.ID, action)
		requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
		updated, err = repo.UpdateRecord(ctx, allowed, project.ID, guarded.ID, action)
		must(t, err)
		if updated.Title != title {
			t.Fatalf("mapped operation did not persist the title in %s: %+v", project.Name, updated)
		}
	}
	check(direct, directRecords, targetMember, sourceMember, "12")
	check(templated, templateRecords, targetMember, sourceMember, "12")
	check(sibling, siblingRecords, sourceMember, targetMember, "12")

	local, err := repo.Config(ctx, owner, templated.ID)
	must(t, err)
	local.Modules[0].Icon = "board"
	local, err = repo.PublishConfig(ctx, owner, templated.ID, local)
	must(t, err)
	secondDefinition := newDefinition(firstSpace.DraftRevision, labelTwo, false)
	secondSpace := publishAccessPolicyRelease(t, repo, owner, space.ID, secondDefinition)
	modules[0].Name = moduleTwo
	secondDraft, err := repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: firstDraft.DraftRevision, Name: template.Name, SpaceConfiguration: &secondDefinition, Modules: &modules,
	})
	must(t, err)
	secondTemplate, err := repo.PublishTemplateDraft(ctx, owner, template.ID, secondDraft.DraftRevision)
	must(t, err)
	spacePreview, err := repo.PreviewProjectSpaceRelease(ctx, owner, direct.ID, secondSpace.Revision)
	must(t, err)
	if len(spacePreview.Issues) != 0 {
		t.Fatalf("mapped project could not adopt the next space version: %+v", spacePreview)
	}
	adopted, err := repo.AdoptProjectSpaceRelease(ctx, owner, direct.ID, spacePreview.ProjectRevision, secondSpace.Revision)
	must(t, err)
	if adopted.SpaceReleaseRevision != secondSpace.Revision {
		t.Fatalf("unexpected adopted space release: %+v", adopted)
	}
	upgrade := store.ProjectTemplateUpgradeInput{TemplateRevision: secondTemplate.Revision, ExpectedRevision: local.Revision,
		Sections: []string{"spaceConfiguration", "modules"}}
	upgradePreview, err := repo.PreviewProjectTemplateUpgrade(ctx, owner, templated.ID, upgrade)
	must(t, err)
	requireTemplateUpgradeReady(t, upgradePreview)
	upgraded, err := repo.ApplyProjectTemplateUpgrade(ctx, owner, templated.ID, upgrade, upgradePreview.PreviewHash)
	must(t, err)
	if upgraded.DefinitionSource == nil || upgraded.DefinitionSource.TemplateRevision != secondTemplate.Revision ||
		len(upgraded.Modules) != 1 || upgraded.Modules[0].Name != moduleTwo || upgraded.Modules[0].Icon != "board" ||
		!slices.Equal(upgraded.Modules[0].VisibleGroupIDs, []string{target.ID}) {
		t.Fatalf("template upgrade changed the effective mapping, identity or local module edit: %+v", upgraded)
	}
	for _, sample := range []struct {
		project store.Project
		actor   store.Principal
		want    bool
	}{{templated, targetMember, true}, {templated, sourceMember, false}, {sibling, sourceMember, true}, {sibling, targetMember, false}} {
		workspace, err := repo.Workspace(ctx, sample.actor, sample.project.ID)
		must(t, err)
		if found := slices.ContainsFunc(workspace.Modules, func(module store.Module) bool { return module.ID == moduleID }); found != sample.want {
			t.Fatalf("wrong module visibility for %s in %s: %+v", sample.actor.MemberID, sample.project.Name, workspace.Modules)
		}
	}
	check(direct, directRecords, targetMember, sourceMember, "14")
	check(templated, templateRecords, targetMember, sourceMember, "14")
	check(sibling, siblingRecords, sourceMember, targetMember, "14")
	for _, project := range []store.Project{direct, templated} {
		newItem, err := repo.CreateRecord(ctx, targetMember, project.ID, store.CreateRecordInput{TypeID: "restricted", Title: "采用新版本"}, "")
		must(t, err)
		if newItem.Workflow == nil || newItem.Workflow.Statuses[0].Name != labelTwo {
			t.Fatalf("new work did not use the later definition in %s: %+v", project.Name, newItem)
		}
	}

	captured, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{Name: "采集映射后的空间项目", ProjectID: direct.ID})
	must(t, err)
	published, err := repo.TemplateRelease(ctx, owner, captured.ID, captured.Revision)
	must(t, err)
	if !published.IndependentDefinitions || published.SpaceReleaseRevision != 0 || published.SpaceConfiguration == nil {
		t.Fatalf("captured mapped project continued referencing the original unmapped release: %+v", published)
	}
	defs := published.SpaceConfiguration.Types
	if !slices.Equal(defs[0].ReadGroupIDs, []string{target.ID}) || !slices.Equal(defs[1].FieldBindings[0].ReadGroupIDs, []string{target.ID}) ||
		!slices.Equal(defs[1].FieldBindings[0].WriteGroupIDs, []string{target.ID}) || !slices.Equal(defs[2].ActionPolicy.Update.GroupIDs, []string{target.ID}) {
		t.Fatalf("capture did not preserve effective group references: %+v", defs)
	}
	clone := create(store.CreateProjectInput{Name: "从采集版创建", TemplateID: captured.ID, TemplateRevision: captured.Revision})
	item, err := repo.CreateRecord(ctx, targetMember, clone.ID, store.CreateRecordInput{TypeID: "restricted", Title: "采集版实际授权"}, "")
	must(t, err)
	_, err = repo.Record(ctx, sourceMember, clone.ID, item.ID)
	requireStatus(t, err, http.StatusNotFound)
}

func sameMappingTestTemplatePin(left, right *store.ProjectTemplateDefinitionSource) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}
