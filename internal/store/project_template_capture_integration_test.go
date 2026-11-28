package store_test

import (
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectTemplateCapturePreviewAndProvenanceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	otherAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	spaceMember := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	foreign := bootstrapLocalTestPrincipal(t, db)
	space, err := repo.CreateSpace(ctx, owner, "保存项目模板的来源空间")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, otherAdmin.MemberID, "admin")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, spaceMember.MemberID, "member")
	must(t, err)
	_, err = repo.ReplaceSpaceBusinessLines(ctx, owner, space.ID, store.ReplaceBusinessLineDirectoryInput{
		Items: []store.BusinessLineDefinition{{ID: "local-line", RoutingKey: "work", Name: "本地业务线", Active: true}},
	})
	must(t, err)

	newSource := func(name, typeName, viewName string) (store.Project, store.ProjectConfig, store.SavedView) {
		t.Helper()
		project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: name, SpaceID: space.ID})
		must(t, err)
		definitions := sampleSpaceConfiguration()
		definitions.Types[0].Name = typeName
		draft, err := repo.SaveProjectDefinitionDraft(ctx, owner, project.ID, store.SaveProjectDefinitionDraftInput{
			BaseProjectRevision: 1, Configuration: definitions,
		})
		must(t, err)
		config, err := repo.PublishProjectDefinitionDraft(ctx, owner, project.ID, store.PublishProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
		})
		must(t, err)
		view, err := repo.CreateView(ctx, owner, project.ID, store.ViewInput{
			Name: viewName, TypeID: "bug", Mode: "list", Visibility: "shared",
			BusinessLineFilter: &store.BusinessLineFilter{RoutingKeys: []string{"work"}},
		})
		must(t, err)
		config.Modules = []store.Module{{ID: "issues", Name: typeName, TypeID: "bug", DefaultViewID: view.ID}}
		config, err = repo.PublishConfig(ctx, owner, project.ID, config)
		must(t, err)
		return project, config, view
	}
	firstSource, sourceConfig, shared := newSource("首份来源项目", "已发布的缺陷", "发布视图")
	secondSource, secondSourceConfig, secondShared := newSource("同空间的另一来源项目", "第二个项目定义", "另一可移植视图")
	_, err = repo.SetProjectMember(ctx, owner, firstSource.ID, otherAdmin.MemberID, "admin")
	must(t, err)
	_, err = repo.SetProjectMember(ctx, owner, firstSource.ID, spaceMember.MemberID, "editor")
	must(t, err)
	private, err := repo.CreateView(ctx, owner, firstSource.ID, store.ViewInput{Name: "来源人的个人视图", TypeID: "bug", Mode: "list", Visibility: "private"})
	must(t, err)
	_, err = repo.CreateView(ctx, owner, firstSource.ID, store.ViewInput{Name: "依赖来源业务线标识的视图", TypeID: "bug", Mode: "list", Visibility: "shared",
		BusinessLineFilter: &store.BusinessLineFilter{LineIDs: []string{"local-line"}},
	})
	must(t, err)
	_, err = repo.CreateRecord(ctx, owner, firstSource.ID, store.CreateRecordInput{TypeID: "bug", Title: "仅来源项目中的工作项"}, "")
	must(t, err)
	unpublished, err := repo.ProjectDefinitionDraft(ctx, owner, firstSource.ID)
	must(t, err)
	unpublished.Configuration.Types[0].Name = "未发布的改动不得采集"
	_, err = repo.SaveProjectDefinitionDraft(ctx, owner, firstSource.ID, store.SaveProjectDefinitionDraftInput{
		Revision: unpublished.Revision, BaseProjectRevision: sourceConfig.Revision, Configuration: unpublished.Configuration,
	})
	must(t, err)

	rowCounts := func() [7]int64 {
		t.Helper()
		var counts [7]int64
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM project_templates WHERE tenant_id=$1),
			(SELECT count(*) FROM project_template_drafts WHERE tenant_id=$1),
			(SELECT count(*) FROM project_template_revisions WHERE tenant_id=$1),
			(SELECT count(*) FROM audit_events WHERE tenant_id=$1),
			(SELECT count(*) FROM event_outbox WHERE tenant_id=$1),
			(SELECT count(*) FROM space_config_audit_events WHERE tenant_id=$1),
			(SELECT count(*) FROM space_config_outbox WHERE tenant_id=$1)`, owner.TenantID).
			Scan(&counts[0], &counts[1], &counts[2], &counts[3], &counts[4], &counts[5], &counts[6]))
		return counts
	}
	assertUnchanged := func(before [7]int64) {
		t.Helper()
		if after := rowCounts(); before != after {
			t.Fatalf("preview or rejected capture wrote template, audit, or event rows: %v -> %v", before, after)
		}
	}
	preview := func(actor store.Principal, projectID string) store.ProjectTemplateCapturePreview {
		t.Helper()
		result, err := repo.PreviewProjectTemplateCapture(ctx, actor, projectID, false)
		must(t, err)
		if result.ProjectID != projectID || len(result.PreviewHash) != 64 {
			t.Fatalf("capture preview is missing a source project or confirmation: %+v", result)
		}
		return result
	}
	renameView := func(projectID string, view store.SavedView, name string) store.SavedView {
		t.Helper()
		input := view.ViewInput
		input.Name = name
		updated, err := repo.UpdateView(ctx, owner, projectID, view.ID, input)
		must(t, err)
		return updated
	}
	rejectCreate := func(actor store.Principal, projectID, hash string) {
		t.Helper()
		before := rowCounts()
		_, err := repo.CreateTemplate(ctx, actor, store.CreateTemplateInput{
			ProjectID: projectID, Name: "应拒绝的确认", DraftOnly: true, CapturePreviewHash: hash,
		})
		requireDomainError(t, err, http.StatusConflict, "stale_template_capture_preview")
		assertUnchanged(before)
	}

	before := rowCounts()
	_, err = repo.PreviewProjectTemplateCapture(ctx, spaceMember, firstSource.ID, false)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.PreviewProjectTemplateCapture(ctx, otherAdmin, secondSource.ID, false)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.PreviewProjectTemplateCapture(ctx, foreign, firstSource.ID, false)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	original := preview(owner, firstSource.ID)
	if original.SourceProjectConfigRevision != sourceConfig.Revision || original.SpaceConfiguration == nil ||
		original.SpaceConfiguration.Types[0].Name != "已发布的缺陷" || len(original.Configuration.Modules) != 1 ||
		original.Configuration.Modules[0].DefaultViewID != shared.ID || len(original.SharedViews) != 1 ||
		original.SharedViews[0].SourceID != shared.ID || original.SharedViews[0].Name != shared.Name {
		t.Fatalf("capture preview included an unpublished or source-only object or lost a portable reference: %+v", original)
	}
	if same := preview(owner, firstSource.ID); !reflect.DeepEqual(original, same) {
		t.Fatal("equal capture inputs did not return a stable portable preview")
	}
	if another := preview(otherAdmin, firstSource.ID); another.PreviewHash == original.PreviewHash {
		t.Fatal("two authorized administrators received the same confirmation")
	}
	assertUnchanged(before)
	rejectCreate(otherAdmin, firstSource.ID, original.PreviewHash)
	rejectCreate(owner, secondSource.ID, original.PreviewHash)
	before = rowCounts()
	_, err = repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		SpaceID: space.ID, IndependentDefinitions: true, DraftOnly: true, Name: "无项目的确认", CapturePreviewHash: original.PreviewHash,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_template_capture_preview")
	assertUnchanged(before)
	renameView(firstSource.ID, private, "仅改个人视图")
	if unchanged := preview(owner, firstSource.ID); unchanged.PreviewHash != original.PreviewHash {
		t.Fatal("irrelevant private view changes invalidated portable capture")
	}

	sourceConfig.Modules[0].Name = "保存前修改的导航"
	sourceConfig, err = repo.PublishConfig(ctx, owner, firstSource.ID, sourceConfig)
	must(t, err)
	rejectCreate(owner, firstSource.ID, original.PreviewHash)
	viewBefore := preview(owner, firstSource.ID)
	shared = renameView(firstSource.ID, shared, "当前已改名的共享视图")
	fresh := preview(owner, firstSource.ID)
	if fresh.SourceProjectConfigRevision != viewBefore.SourceProjectConfigRevision || fresh.SourceProjectConfigRevision != sourceConfig.Revision ||
		fresh.PreviewHash == viewBefore.PreviewHash || len(fresh.SharedViews) != 1 || fresh.SharedViews[0].Name != shared.Name {
		t.Fatalf("shared view changes did not alter the confirmation independently of source config revision: %+v -> %+v", viewBefore, fresh)
	}
	rejectCreate(owner, firstSource.ID, viewBefore.PreviewHash)
	created, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		ProjectID: firstSource.ID, Name: "来自项目的独立模板", DraftOnly: true, CapturePreviewHash: fresh.PreviewHash,
	})
	must(t, err)
	if created.Revision != 0 || !created.IndependentDefinitions {
		t.Fatalf("confirmed capture did not create an independent draft: %+v", created)
	}
	draft, err := repo.TemplateDraft(ctx, owner, created.ID)
	must(t, err)
	if draft.ProjectID != firstSource.ID || draft.SourceProjectConfigRevision != fresh.SourceProjectConfigRevision ||
		!reflect.DeepEqual(draft.Configuration, fresh.Configuration) || !reflect.DeepEqual(draft.SpaceConfiguration, fresh.SpaceConfiguration) ||
		!reflect.DeepEqual(draft.SharedViews, fresh.SharedViews) {
		t.Fatalf("saved draft diverged from preview: draft=%+v preview=%+v", draft, fresh)
	}
	summaries, err := repo.TemplateDrafts(ctx, owner)
	must(t, err)
	found := false
	for _, summary := range summaries {
		if summary.ID == created.ID {
			found = summary.ProjectID == firstSource.ID && summary.SourceProjectConfigRevision == fresh.SourceProjectConfigRevision
		}
	}
	if !found {
		t.Fatalf("draft listing did not expose authorized source provenance: %+v", summaries)
	}

	// A later source edit and a title-only template edit leave the captured snapshot intact.
	renameView(firstSource.ID, shared, "来源后续的另一视图名称")
	draft, err = repo.SaveTemplateDraft(ctx, owner, created.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: "发布前只改模板名称",
	})
	must(t, err)
	// Independent template edits advance the template's definition revision.
	expectedDefinition := *fresh.SpaceConfiguration
	expectedDefinition.Revision = draft.DraftRevision
	if draft.SourceProjectConfigRevision != fresh.SourceProjectConfigRevision || !reflect.DeepEqual(draft.SpaceConfiguration, &expectedDefinition) ||
		!reflect.DeepEqual(draft.SharedViews, fresh.SharedViews) {
		t.Fatalf("editing a template without recapture changed its origin: %+v", draft)
	}
	published, err := repo.PublishTemplateDraft(ctx, owner, created.ID, draft.DraftRevision)
	must(t, err)
	if published.SourceProjectID != firstSource.ID || published.SourceProjectConfigRevision != fresh.SourceProjectConfigRevision {
		t.Fatalf("publication receipt lost its source: %+v", published)
	}
	first, err := repo.TemplateRelease(ctx, owner, created.ID, published.Revision)
	must(t, err)
	if first.SourceProjectID != firstSource.ID || first.SourceProjectConfigRevision != fresh.SourceProjectConfigRevision ||
		!reflect.DeepEqual(first.Configuration, fresh.Configuration) || !reflect.DeepEqual(first.SpaceConfiguration, &expectedDefinition) ||
		!reflect.DeepEqual(first.SharedViews, fresh.SharedViews) {
		t.Fatalf("stored release did not preserve captured history: config changed=%v definition changed=%v views changed=%v",
			!reflect.DeepEqual(first.Configuration, fresh.Configuration), !reflect.DeepEqual(first.SpaceConfiguration, &expectedDefinition),
			!reflect.DeepEqual(first.SharedViews, fresh.SharedViews))
	}
	memberRelease, err := repo.TemplateRelease(ctx, spaceMember, created.ID, first.Revision)
	must(t, err)
	if memberRelease.SourceProjectID != "" || memberRelease.SourceProjectConfigRevision != 0 || memberRelease.Revision != first.Revision {
		t.Fatalf("ordinary template viewer could see internal provenance or lost release access: %+v", memberRelease)
	}
	_, err = repo.TemplateRelease(ctx, foreign, created.ID, first.Revision)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")

	secondBefore := preview(owner, secondSource.ID)
	secondShared = renameView(secondSource.ID, secondShared, "重新采集时的视图")
	secondFresh := preview(owner, secondSource.ID)
	if secondBefore.SourceProjectConfigRevision != secondSourceConfig.Revision || secondFresh.SourceProjectConfigRevision != secondSourceConfig.Revision ||
		secondBefore.PreviewHash == secondFresh.PreviewHash {
		t.Fatal("recapture fixture had no independent change at the same revision")
	}
	sealedDraft, err := repo.TemplateDraft(ctx, owner, created.ID)
	must(t, err)
	recapture := store.SaveProjectTemplateDraftInput{DraftRevision: sealedDraft.DraftRevision, ProjectID: secondSource.ID,
		Name: "同一模板的新来源", CapturePreviewHash: secondBefore.PreviewHash}
	before = rowCounts()
	_, err = repo.SaveTemplateDraft(ctx, owner, created.ID, recapture)
	requireDomainError(t, err, http.StatusConflict, "stale_template_capture_preview")
	unchanged, err := repo.TemplateDraft(ctx, owner, created.ID)
	must(t, err)
	if !reflect.DeepEqual(unchanged, sealedDraft) {
		t.Fatalf("rejected recapture modified the existing draft: %+v", unchanged)
	}
	assertUnchanged(before)
	recapture.CapturePreviewHash = secondFresh.PreviewHash
	secondDraft, err := repo.SaveTemplateDraft(ctx, owner, created.ID, recapture)
	must(t, err)
	if secondDraft.ProjectID != secondSource.ID || secondDraft.SourceProjectConfigRevision != secondFresh.SourceProjectConfigRevision ||
		secondDraft.DraftRevision != sealedDraft.DraftRevision+1 || len(secondDraft.SharedViews) != 1 || secondDraft.SharedViews[0].Name != secondShared.Name {
		t.Fatalf("confirmed recapture did not adopt the fresh source: %+v", secondDraft)
	}
	second, err := repo.PublishTemplateDraft(ctx, owner, created.ID, secondDraft.DraftRevision)
	must(t, err)
	if second.Revision != first.Revision+1 || second.SourceProjectID != secondSource.ID || second.SourceProjectConfigRevision != secondFresh.SourceProjectConfigRevision ||
		second.SpaceConfiguration == nil || second.SpaceConfiguration.Types[0].Name != "第二个项目定义" {
		t.Fatalf("new immutable release lost recapture provenance: %+v", second)
	}
	stillFirst, err := repo.TemplateRelease(ctx, owner, created.ID, first.Revision)
	must(t, err)
	if !reflect.DeepEqual(stillFirst, first) {
		t.Fatalf("recapture rewrote previous release provenance or snapshot: %+v", stillFirst)
	}
	firstAsOtherAdmin, err := repo.TemplateRelease(ctx, otherAdmin, created.ID, first.Revision)
	must(t, err)
	secondAsOtherAdmin, err := repo.TemplateRelease(ctx, otherAdmin, created.ID, second.Revision)
	must(t, err)
	if firstAsOtherAdmin.SourceProjectID != firstSource.ID || firstAsOtherAdmin.SourceProjectConfigRevision != first.SourceProjectConfigRevision ||
		secondAsOtherAdmin.SourceProjectID != "" || secondAsOtherAdmin.SourceProjectConfigRevision != 0 || secondAsOtherAdmin.SpaceConfiguration == nil {
		t.Fatalf("template administration exposed provenance without per-release source access: first=%+v second=%+v", firstAsOtherAdmin, secondAsOtherAdmin)
	}
	clone, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "使用采集首版的项目", SpaceID: space.ID,
		TemplateID: created.ID, TemplateRevision: first.Revision,
	})
	must(t, err)
	workspace, err := repo.Workspace(ctx, owner, clone.ID)
	must(t, err)
	if len(workspace.Records) != 0 || len(workspace.Members) != 1 || workspace.DefinitionConfiguration == nil ||
		workspace.DefinitionConfiguration.Types[0].Name != "已发布的缺陷" {
		t.Fatalf("instantiation copied source records, members, or unpublished definitions: %+v", workspace)
	}
	builtin, err := repo.TemplateRelease(ctx, owner, "software", 1)
	must(t, err)
	if builtin.SourceProjectID != "" || builtin.SourceProjectConfigRevision != 0 {
		t.Fatalf("template with no source project reported provenance: %+v", builtin)
	}

	t.Run("source project demotion redacts independent capture history", func(t *testing.T) {
		ctx := t.Context()
		independent, err := repo.CreateTemplate(ctx, otherAdmin, store.CreateTemplateInput{
			ProjectID: firstSource.ID, Name: "独立另存后保留可移植配置", DraftOnly: true, IndependentDefinitions: true,
		})
		must(t, err)
		independentRelease, err := repo.PublishTemplateDraft(ctx, otherAdmin, independent.ID, 1)
		must(t, err)
		priorDraft, err := repo.TemplateDraft(ctx, otherAdmin, independent.ID)
		must(t, err)
		priorRelease, err := repo.TemplateRelease(ctx, otherAdmin, independent.ID, independentRelease.Revision)
		must(t, err)
		if !priorDraft.SpaceAuthored || priorDraft.ProjectID != firstSource.ID || priorDraft.SourceProjectConfigRevision != sourceConfig.Revision ||
			priorRelease.SourceProjectID != firstSource.ID || priorRelease.SourceProjectConfigRevision != sourceConfig.Revision ||
			priorDraft.SpaceConfiguration == nil || priorRelease.SpaceConfiguration == nil || len(priorRelease.SharedViews) != 1 {
			t.Fatalf("independent capture lacked source provenance or portable contents before demotion: draft=%+v release=%+v", priorDraft, priorRelease)
		}

		_, err = repo.SetProjectMember(ctx, owner, firstSource.ID, otherAdmin.MemberID, "editor")
		must(t, err)
		priorDraft.ProjectID, priorDraft.SourceProjectConfigRevision = "", 0
		priorRelease.SourceProjectID, priorRelease.SourceProjectConfigRevision = "", 0

		currentDraft, err := repo.TemplateDraft(ctx, otherAdmin, independent.ID)
		must(t, err)
		if !reflect.DeepEqual(currentDraft, priorDraft) {
			t.Fatalf("source demotion disclosed provenance or changed the portable draft: %+v", currentDraft)
		}
		currentRelease, err := repo.TemplateRelease(ctx, otherAdmin, independent.ID, priorRelease.Revision)
		must(t, err)
		if !reflect.DeepEqual(currentRelease, priorRelease) {
			t.Fatalf("source demotion disclosed provenance or changed the portable release: %+v", currentRelease)
		}
		summaries, err := repo.TemplateDrafts(ctx, otherAdmin)
		must(t, err)
		for _, summary := range summaries {
			if summary.ID == independent.ID {
				if !reflect.DeepEqual(summary, priorDraft.ProjectTemplateDraftSummary) {
					t.Fatalf("draft catalog disclosed revoked provenance or changed template metadata: %+v", summary)
				}
				return
			}
		}
		t.Fatal("source project demotion hid the independently managed template from its space administrator")
	})
}
