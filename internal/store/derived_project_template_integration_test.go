package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
)

func TestDerivedProjectTemplateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "template-derivation"}
	member := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "模板系列")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, member.MemberID, "member")
	must(t, err)
	otherSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "其他空间")
	must(t, err)
	definitions := sampleProjectDefinition()
	definitions.Revision = 1
	definitions.Types = append(definitions.Types, store.ProjectWorkItemType{ID: "repair-task", Key: "repair-task", Name: "修复工序", IsTask: true})
	base := publishDefinitionFixture(t, repo, owner, space.ID, definitions)
	source, err := createTemplateFromDefinition(ctx, repo, owner, store.CreateTemplateInput{
		Name: "基准模板", SpaceID: space.ID, DraftOnly: true}, base.Revision)
	must(t, err)
	input := store.CreateTemplateInput{Name: "紧急处理模板", SpaceID: space.ID, DraftOnly: true,
		SourceTemplateID: source.ID, SourceTemplateRevision: 1}
	_, err = definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), input)
	requireDomainError(t, err, http.StatusNotFound, "template_release_not_found")
	modules := []store.Module{{ID: "bugs", TypeID: "bug", Name: "缺陷导航", DefaultViewID: "bug-view"}}
	views := []store.ProjectTemplateSharedView{{SourceID: "bug-view", ViewInput: store.ViewInput{
		Name: "打开的缺陷", TypeID: "bug", Mode: "list", Visibility: "shared", StatusID: "open",
	}}}
	tasks := []store.TaskTemplate{{ID: "repair-pack", Name: "修复工序模板", ParentTypeID: "bug",
		Items: []store.TaskTemplateItem{{ID: "fix", TypeID: "repair-task", Title: "修复", AssigneeRoleID: "developer"}},
	}}
	automation := []store.AutomationTemplate{{ID: "fill-evidence", Name: "记录待验证",
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Action:  store.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"待验证"`)}},
	}}
	sourceDraft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), source.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: templateDraftRevision(t, repo, owner, source.ID), Name: source.Name, Modules: &modules, TaskTemplates: &tasks, SharedViews: &views, AutomationTemplates: &automation,
	})
	must(t, err)
	first, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), source.ID, store.PublishProjectTemplateDraftInput{DraftRevision: sourceDraft.DraftRevision})
	must(t, err)
	modules[0].Name = "新版缺陷导航"
	sourceDraft, err = definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), source.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: sourceDraft.DraftRevision, Name: source.Name, Modules: &modules,
	})
	must(t, err)
	second, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), source.ID, store.PublishProjectTemplateDraftInput{DraftRevision: sourceDraft.DraftRevision})
	must(t, err)
	if first.Revision != 1 || second.Revision != 2 || second.Configuration.Modules[0].Name != "新版缺陷导航" {
		t.Fatalf("incorrect source release fixture: first=%+v second=%+v", first.Template, second)
	}
	_, err = definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(member), input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	wrongSpace := input
	wrongSpace.SpaceID = otherSpace.ID
	_, err = definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), wrongSpace)
	requireDomainError(t, err, http.StatusNotFound, "template_release_not_found")
	unknownRelease := input
	unknownRelease.SourceTemplateRevision = 99
	_, err = definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), unknownRelease)
	requireDomainError(t, err, http.StatusNotFound, "template_release_not_found")
	_, err = definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(member), unknownRelease)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	for _, change := range []func(*store.CreateTemplateInput){
		func(input *store.CreateTemplateInput) { input.SourceTemplateID = "" },
		func(input *store.CreateTemplateInput) { input.SourceTemplateRevision = 0 },
		func(input *store.CreateTemplateInput) { input.DraftOnly = false },
		func(input *store.CreateTemplateInput) { input.ProjectID = "another-source" },
	} {
		invalid := input
		change(&invalid)
		_, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), invalid)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_template_source")
	}

	variant, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), input)
	must(t, err)
	if variant.ID == source.ID || variant.Name != input.Name || variant.Revision != 0 {
		t.Fatalf("expected a new independent draft: %+v", variant)
	}
	_, err = definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(owner), variant.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	draft, err := definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(owner), variant.ID)
	must(t, err)
	// A template's definition has no revision of its own; the draft revision tracks edits.
	if draft.DraftRevision != 1 || draft.Definition == nil || draft.Definition.Revision != 0 {
		t.Fatalf("derivative retained a source scope or revision: %+v", draft)
	}
	historicalDefinitions := *first.Definition
	if !reflect.DeepEqual(*draft.Definition, historicalDefinitions) ||
		!reflect.DeepEqual(draft.Configuration.Modules, first.Configuration.Modules) ||
		!reflect.DeepEqual(draft.Configuration.TaskTemplates, first.Configuration.TaskTemplates) ||
		!reflect.DeepEqual(draft.Configuration.AutomationTemplates, first.Configuration.AutomationTemplates) ||
		!reflect.DeepEqual(draft.SharedViews, first.SharedViews) {
		t.Fatalf("derivative did not retain all historical configuration: first=%+v draft=%+v", first, draft)
	}
	var audited int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_audit_events a JOIN space_event_outbox o ON o.event_id = a.id
		WHERE a.tenant_id = $1 AND a.space_id = $2 AND a.actor_member_id = $3 AND a.request_id = $4
		AND a.event_type = 'space.project_template_draft_derived' AND o.event_type = a.event_type
		AND a.details = o.payload -> 'data' AND a.details ->> 'templateId' = $5
		AND a.details ->> 'sourceTemplateId' = $6 AND a.details ->> 'sourceTemplateRevision' = '1'
		AND a.details ->> 'draftRevision' = '1'`, owner.TenantID, space.ID, owner.MemberID, owner.RequestID, variant.ID, source.ID).Scan(&audited))
	if audited != 1 {
		t.Fatalf("expected one transactional derivation audit/outbox pair, got %d", audited)
	}

	modules[0].Name = "基准草稿中未发布的导航"
	_, err = definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), source.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: sourceDraft.DraftRevision, Name: source.Name, Modules: &modules,
	})
	must(t, err)
	currentVariant, err := definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(owner), variant.ID)
	must(t, err)
	if !reflect.DeepEqual(currentVariant, draft) {
		t.Fatal("source draft edit changed the derivative draft")
	}
	draft.Definition.Types[0].Name = "紧急缺陷"
	draft, err = definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), variant.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: draft.Name, Definition: draft.Definition,
	})
	must(t, err)
	preview, err := definitionServiceForTest(repo).ValidateTemplateDraftPublication(ctx, definitionActorForTest(owner), variant.ID, draft.DraftRevision)
	must(t, err)
	if !preview.CanPublish {
		t.Fatalf("edited derivative could not be published: %+v", preview.Issues)
	}
	variantRelease, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), variant.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	original, err := definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(owner), source.ID, first.Revision)
	must(t, err)
	if !reflect.DeepEqual(original, first) {
		t.Fatal("derivative edit or publication changed its source release")
	}
	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{
		Name: "按派生版本建项", SpaceID: space.ID, TemplateID: variant.ID, TemplateRevision: variantRelease.Revision,
	})
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	if config.Types[0].Name != "紧急缺陷" {
		t.Fatalf("project failed to adopt the derivative's own definitions: %+v", config)
	}
	input.SourceTemplateID, input.SourceTemplateRevision = variant.ID, variantRelease.Revision
	copy, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), input)
	must(t, err)
	copyDraft, err := definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(owner), copy.ID)
	must(t, err)
	if copyDraft.Definition == nil || copyDraft.Definition.Types[0].Name != "紧急缺陷" ||
		!reflect.DeepEqual(copyDraft.Configuration.AutomationTemplates, variantRelease.Configuration.AutomationTemplates) {
		t.Fatalf("derivation from an independent template lost data: %+v", copyDraft)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox ADD CONSTRAINT reject_derive_event
		CHECK (event_type <> 'space.project_template_draft_derived') NOT VALID`)
	must(t, err)
	input.Name = "待回滚模板"
	if _, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), input); err == nil {
		t.Fatal("expected outbox failure to reject template derivation")
	}
	var roots, drafts, events int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM project_templates WHERE tenant_id = $1 AND space_id = $2 AND name = $3),
		(SELECT count(*) FROM project_template_drafts WHERE tenant_id = $1 AND space_id = $2 AND name = $3),
		(SELECT count(*) FROM space_audit_events WHERE tenant_id = $1 AND space_id = $2 AND event_type = 'space.project_template_draft_derived')`,
		owner.TenantID, space.ID, input.Name).Scan(&roots, &drafts, &events))
	if roots != 0 || drafts != 0 || events != 2 {
		t.Fatalf("outbox failure leaked derived templates, drafts, or events: %d, %d, %d", roots, drafts, events)
	}
}
