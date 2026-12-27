package definition_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestDerivedProjectTemplateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "template-derivation"}
	member := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "模板系列")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, member.MemberID, "member")
	must(t, err)
	otherSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "其他空间")
	must(t, err)
	definitions := projectfixture.SampleDefinition()
	definitions.Revision = 1
	definitions.Types = append(definitions.Types, configmodel.ProjectWorkItemType{ID: "repair-task", Key: "repair-task", Name: "修复工序", IsTask: true})
	source, err := saveNamedTemplateFixture(ctx, repo, owner, configmodel.CreateTemplateInput{
		Name: "基准模板", SpaceID: space.ID,
	}, definitions)
	must(t, err)
	input := configmodel.CreateTemplateInput{Name: "紧急处理模板", SpaceID: space.ID, DraftOnly: true,
		SourceTemplateID: source.ID, SourceTemplateRevision: 1}
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), input)
	requireDomainError(t, err, http.StatusNotFound, "template_release_not_found")
	modules := []configmodel.Module{{ID: "bugs", TypeID: "bug", Name: "缺陷导航", DefaultViewID: "bug-view"}}
	views := []configmodel.ProjectTemplateSharedView{{SourceID: "bug-view", ViewInput: configmodel.ViewInput{
		Name: "打开的缺陷", TypeID: "bug", Mode: "list", Visibility: "shared", StatusID: "open",
	}}}
	tasks := []configmodel.TaskTemplate{{ID: "repair-pack", Name: "修复工序模板", ParentTypeID: "bug",
		Items: []configmodel.TaskTemplateItem{{ID: "fix", TypeID: "repair-task", Title: "修复", AssigneeRoleID: "developer"}},
	}}
	automation := []configmodel.AutomationTemplate{{ID: "fill-evidence", Name: "记录待验证",
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"待验证"`)}}},
	}}
	sourceDraft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), source.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: source.DraftRevision, Name: source.Name, Modules: &modules, TaskTemplates: &tasks, SharedViews: &views, AutomationTemplates: &automation,
	})
	must(t, err)
	first, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), source.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: sourceDraft.DraftRevision})
	must(t, err)
	modules[0].Name = "新版缺陷导航"
	sourceDraft, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), source.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: sourceDraft.DraftRevision, Name: source.Name, Modules: &modules,
	})
	must(t, err)
	second, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), source.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: sourceDraft.DraftRevision})
	must(t, err)
	if first.Revision != 1 || second.Revision != 2 || second.Configuration.Modules[0].Name != "新版缺陷导航" {
		t.Fatalf("incorrect source release fixture: first=%+v second=%+v", first.Template, second)
	}
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(member), input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	wrongSpace := input
	wrongSpace.SpaceID = otherSpace.ID
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), wrongSpace)
	requireDomainError(t, err, http.StatusNotFound, "template_release_not_found")
	unknownRelease := input
	unknownRelease.SourceTemplateRevision = 99
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), unknownRelease)
	requireDomainError(t, err, http.StatusNotFound, "template_release_not_found")
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(member), unknownRelease)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	for _, change := range []func(*configmodel.CreateTemplateInput){
		func(input *configmodel.CreateTemplateInput) { input.SourceTemplateID = "" },
		func(input *configmodel.CreateTemplateInput) { input.SourceTemplateRevision = 0 },
		func(input *configmodel.CreateTemplateInput) { input.DraftOnly = false },
	} {
		invalid := input
		change(&invalid)
		_, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), invalid)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_template_source")
	}

	variant, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), input)
	must(t, err)
	if variant.ID == source.ID || variant.Name != input.Name || variant.Revision != 0 {
		t.Fatalf("expected a new independent draft: %+v", variant)
	}
	_, err = repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), variant.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	draft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(owner), variant.ID)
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
	_, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), source.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: sourceDraft.DraftRevision, Name: source.Name, Modules: &modules,
	})
	must(t, err)
	currentVariant, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(owner), variant.ID)
	must(t, err)
	if !reflect.DeepEqual(currentVariant, draft) {
		t.Fatal("source draft edit changed the derivative draft")
	}
	draft.Definition.Types[0].Name = "紧急缺陷"
	draft, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), variant.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: draft.Name, Definition: draft.Definition,
	})
	must(t, err)
	preview, err := repo.Definition.ValidateTemplateDraftPublication(ctx, definitionActorForTest(owner), variant.ID, draft.DraftRevision)
	must(t, err)
	if !preview.CanPublish {
		t.Fatalf("edited derivative could not be published: %+v", preview.Issues)
	}
	variantRelease, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), variant.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	original, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), source.ID, first.Revision)
	must(t, err)
	if !reflect.DeepEqual(original, first) {
		t.Fatal("derivative edit or publication changed its source release")
	}
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{
		Name: "按派生版本建项", SpaceID: space.ID, TemplateID: variant.ID, TemplateRevision: variantRelease.Revision,
	})
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	if config.Types[0].Name != "紧急缺陷" {
		t.Fatalf("project failed to adopt the derivative's own definitions: %+v", config)
	}
	capture, err := repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	mixed := input
	mixed.ProjectID, mixed.CapturePreviewHash = project.ID, capture.PreviewHash
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), mixed)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_template_source")

	input.SourceTemplateID, input.SourceTemplateRevision = variant.ID, variantRelease.Revision
	copy, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), input)
	must(t, err)
	copyDraft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(owner), copy.ID)
	must(t, err)
	if copyDraft.Definition == nil || copyDraft.Definition.Types[0].Name != "紧急缺陷" ||
		!reflect.DeepEqual(copyDraft.Configuration.AutomationTemplates, variantRelease.Configuration.AutomationTemplates) {
		t.Fatalf("derivation from an independent template lost data: %+v", copyDraft)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox ADD CONSTRAINT reject_derive_event
		CHECK (event_type <> 'space.project_template_draft_derived') NOT VALID`)
	must(t, err)
	input.Name = "待回滚模板"
	if _, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), input); err == nil {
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
