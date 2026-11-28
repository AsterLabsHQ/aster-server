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
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "template-derivation"}
	member := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	space, err := repo.CreateSpace(ctx, owner, "模板系列")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, member.MemberID, "member")
	must(t, err)
	otherSpace, err := repo.CreateSpace(ctx, owner, "其他空间")
	must(t, err)
	definitions := sampleSpaceConfiguration()
	definitions.Revision = 1
	definitions.Types = append(definitions.Types, store.SpaceType{ID: "repair-task", Key: "repair-task", Name: "修复工序", IsTask: true})
	base := publishAccessPolicyRelease(t, repo, owner, space.ID, definitions)
	source, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "基准模板", SpaceID: space.ID, SpaceReleaseRevision: base.Revision, DraftOnly: true,
	})
	must(t, err)
	input := store.CreateTemplateInput{Name: "紧急处理模板", SpaceID: space.ID, DraftOnly: true,
		SourceTemplateID: source.ID, SourceTemplateRevision: 1}
	_, err = repo.CreateTemplate(ctx, owner, input)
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
	sourceDraft, err := repo.SaveTemplateDraft(ctx, owner, source.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: source.Name, Modules: &modules, TaskTemplates: &tasks, SharedViews: &views, AutomationTemplates: &automation,
	})
	must(t, err)
	first, err := repo.PublishTemplateDraft(ctx, owner, source.ID, sourceDraft.DraftRevision)
	must(t, err)
	modules[0].Name = "新版缺陷导航"
	sourceDraft, err = repo.SaveTemplateDraft(ctx, owner, source.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: sourceDraft.DraftRevision, Name: source.Name, Modules: &modules,
	})
	must(t, err)
	second, err := repo.PublishTemplateDraft(ctx, owner, source.ID, sourceDraft.DraftRevision)
	must(t, err)
	if first.Revision != 1 || second.Revision != 2 || second.Configuration.Modules[0].Name != "新版缺陷导航" {
		t.Fatalf("incorrect source release fixture: first=%+v second=%+v", first.Template, second)
	}
	_, err = repo.CreateTemplate(ctx, member, input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	wrongSpace := input
	wrongSpace.SpaceID = otherSpace.ID
	_, err = repo.CreateTemplate(ctx, owner, wrongSpace)
	requireDomainError(t, err, http.StatusNotFound, "template_release_not_found")
	unknownRelease := input
	unknownRelease.SourceTemplateRevision = 99
	_, err = repo.CreateTemplate(ctx, owner, unknownRelease)
	requireDomainError(t, err, http.StatusNotFound, "template_release_not_found")
	_, err = repo.CreateTemplate(ctx, member, unknownRelease)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	for _, change := range []func(*store.CreateTemplateInput){
		func(input *store.CreateTemplateInput) { input.SourceTemplateID = "" },
		func(input *store.CreateTemplateInput) { input.SourceTemplateRevision = 0 },
		func(input *store.CreateTemplateInput) { input.DraftOnly = false },
		func(input *store.CreateTemplateInput) { input.ProjectID = "another-source" },
		func(input *store.CreateTemplateInput) { input.SpaceReleaseRevision = 1 },
	} {
		invalid := input
		change(&invalid)
		_, err := repo.CreateTemplate(ctx, owner, invalid)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_template_source")
	}

	variant, err := repo.CreateTemplate(ctx, owner, input)
	must(t, err)
	if variant.ID == source.ID || variant.Name != input.Name || variant.Revision != 0 || !variant.IndependentDefinitions {
		t.Fatalf("expected a new independent draft: %+v", variant)
	}
	_, err = repo.TemplateRelease(ctx, owner, variant.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	draft, err := repo.TemplateDraft(ctx, owner, variant.ID)
	must(t, err)
	if draft.DraftRevision != 1 || draft.SpaceReleaseRevision != 0 || draft.Configuration.SpaceReleaseRevision != 0 || draft.SpaceConfiguration == nil || draft.SpaceConfiguration.Revision != 1 {
		t.Fatalf("derivative retained a source scope or revision: %+v", draft)
	}
	historicalDefinitions := *first.SpaceConfiguration
	historicalDefinitions.Revision = 1
	if !reflect.DeepEqual(*draft.SpaceConfiguration, historicalDefinitions) ||
		!reflect.DeepEqual(draft.Configuration.Modules, first.Configuration.Modules) ||
		!reflect.DeepEqual(draft.Configuration.TaskTemplates, first.Configuration.TaskTemplates) ||
		!reflect.DeepEqual(draft.Configuration.AutomationTemplates, first.Configuration.AutomationTemplates) ||
		!reflect.DeepEqual(draft.SharedViews, first.SharedViews) {
		t.Fatalf("derivative did not retain all historical configuration: first=%+v draft=%+v", first, draft)
	}
	var audited int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_config_audit_events a JOIN space_config_outbox o ON o.event_id = a.id
		WHERE a.tenant_id = $1 AND a.space_id = $2 AND a.actor_member_id = $3 AND a.request_id = $4
		AND a.event_type = 'space.project_template_draft_derived' AND o.event_type = a.event_type
		AND a.details = o.payload -> 'data' AND a.details ->> 'templateId' = $5
		AND a.details ->> 'sourceTemplateId' = $6 AND a.details ->> 'sourceTemplateRevision' = '1'
		AND a.details ->> 'draftRevision' = '1'`, owner.TenantID, space.ID, owner.MemberID, owner.RequestID, variant.ID, source.ID).Scan(&audited))
	if audited != 1 {
		t.Fatalf("expected one transactional derivation audit/outbox pair, got %d", audited)
	}

	modules[0].Name = "基准草稿中未发布的导航"
	_, err = repo.SaveTemplateDraft(ctx, owner, source.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: sourceDraft.DraftRevision, Name: source.Name, Modules: &modules,
	})
	must(t, err)
	currentVariant, err := repo.TemplateDraft(ctx, owner, variant.ID)
	must(t, err)
	if !reflect.DeepEqual(currentVariant, draft) {
		t.Fatal("source draft edit changed the derivative draft")
	}
	draft.SpaceConfiguration.Types[0].Name = "紧急缺陷"
	draft, err = repo.SaveTemplateDraft(ctx, owner, variant.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: draft.Name, SpaceConfiguration: draft.SpaceConfiguration,
	})
	must(t, err)
	preview, err := repo.ValidateTemplateDraftPublication(ctx, owner, variant.ID, draft.DraftRevision)
	must(t, err)
	if !preview.CanPublish {
		t.Fatalf("edited derivative could not be published: %+v", preview.Issues)
	}
	variantRelease, err := repo.PublishTemplateDraft(ctx, owner, variant.ID, draft.DraftRevision)
	must(t, err)
	original, err := repo.TemplateRelease(ctx, owner, source.ID, first.Revision)
	must(t, err)
	if !reflect.DeepEqual(original, first) {
		t.Fatal("derivative edit or publication changed its source release")
	}
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "按派生版本建项", SpaceID: space.ID, TemplateID: variant.ID, TemplateRevision: variantRelease.Revision,
	})
	must(t, err)
	config, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	if config.DefinitionSource == nil || config.DefinitionSource.TemplateID != variant.ID ||
		config.DefinitionSource.TemplateRevision != variantRelease.Revision || config.Types[0].Name != "紧急缺陷" {
		t.Fatalf("project failed to adopt the derivative's own definitions: %+v", config)
	}
	input.SourceTemplateID, input.SourceTemplateRevision = variant.ID, variantRelease.Revision
	copy, err := repo.CreateTemplate(ctx, owner, input)
	must(t, err)
	copyDraft, err := repo.TemplateDraft(ctx, owner, copy.ID)
	must(t, err)
	if copyDraft.SpaceConfiguration == nil || copyDraft.SpaceConfiguration.Types[0].Name != "紧急缺陷" ||
		!reflect.DeepEqual(copyDraft.Configuration.AutomationTemplates, variantRelease.Configuration.AutomationTemplates) {
		t.Fatalf("derivation from an independent template lost data: %+v", copyDraft)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE space_config_outbox ADD CONSTRAINT reject_derive_event
		CHECK (event_type <> 'space.project_template_draft_derived') NOT VALID`)
	must(t, err)
	input.Name = "待回滚模板"
	if _, err := repo.CreateTemplate(ctx, owner, input); err == nil {
		t.Fatal("expected outbox failure to reject template derivation")
	}
	var roots, drafts, events int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM project_templates WHERE tenant_id = $1 AND space_id = $2 AND name = $3),
		(SELECT count(*) FROM project_template_drafts WHERE tenant_id = $1 AND space_id = $2 AND name = $3),
		(SELECT count(*) FROM space_config_audit_events WHERE tenant_id = $1 AND space_id = $2 AND event_type = 'space.project_template_draft_derived')`,
		owner.TenantID, space.ID, input.Name).Scan(&roots, &drafts, &events))
	if roots != 0 || drafts != 0 || events != 2 {
		t.Fatalf("outbox failure leaked derived templates, drafts, or events: %d, %d, %d", roots, drafts, events)
	}
}
