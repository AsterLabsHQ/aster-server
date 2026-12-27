package definition_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectTemplateCapturePreviewAndProvenanceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	otherAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	spaceMember := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	foreign := foreignDefinitionAdmin(t, repo)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "保存项目模板的来源空间")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, otherAdmin.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, spaceMember.MemberID, "member")
	must(t, err)
	_, err = repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(owner), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []definitionmodel.BusinessLineDefinition{{ID: "local-line", RoutingKey: "work", Name: "本地业务线", Active: true}},
	})
	must(t, err)

	newSource := func(name, typeName, viewName string) (definitionmodel.Project, configmodel.ProjectConfig, viewsmodel.SavedView) {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID})
		must(t, err)
		definitions := projectfixture.SampleDefinition()
		definitions.Types[0].Name = typeName
		draft, err := repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.SaveProjectDefinitionDraftInput{
			BaseProjectRevision: 1, Configuration: definitions,
		})
		must(t, err)
		config, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PublishProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
		})
		must(t, err)
		view, err := repo.Views.CreateView(ctx, viewActor(owner), project.ID, configmodel.ViewInput{
			Name: viewName, TypeID: "bug", Mode: "list", Visibility: "shared",
			BusinessLineFilter: &viewsmodel.BusinessLineFilter{RoutingKeys: []string{"work"}},
		})
		must(t, err)
		config.Modules = []configmodel.Module{{ID: "issues", Name: typeName, TypeID: "bug", DefaultViewID: view.ID}}
		config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(owner), project.ID, projectContent(config))
		must(t, err)
		return project, config, view
	}
	firstSource, sourceConfig, shared := newSource("首份来源项目", "已发布的缺陷", "发布视图")
	secondSource, secondSourceConfig, secondShared := newSource("同空间的另一来源项目", "第二个项目定义", "另一可移植视图")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), firstSource.ID, otherAdmin.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), firstSource.ID, spaceMember.MemberID, "editor")
	must(t, err)
	private, err := repo.Views.CreateView(ctx, viewActor(owner), firstSource.ID, configmodel.ViewInput{Name: "来源人的个人视图", TypeID: "bug", Mode: "list", Visibility: "private"})
	must(t, err)
	_, err = repo.Views.CreateView(ctx, viewActor(owner), firstSource.ID, configmodel.ViewInput{Name: "依赖来源业务线标识的视图", TypeID: "bug", Mode: "list", Visibility: "shared",
		BusinessLineFilter: &viewsmodel.BusinessLineFilter{LineIDs: []string{"local-line"}},
	})
	must(t, err)
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), firstSource.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "仅来源项目中的工作项"}, "")
	must(t, err)
	unpublished, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), firstSource.ID)
	must(t, err)
	unpublished.Configuration.Types[0].Name = "未发布的改动不得采集"
	_, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), firstSource.ID, configmodel.SaveProjectDefinitionDraftInput{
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
			(SELECT count(*) FROM space_audit_events WHERE tenant_id=$1),
			(SELECT count(*) FROM space_event_outbox WHERE tenant_id=$1)`, owner.TenantID).
			Scan(&counts[0], &counts[1], &counts[2], &counts[3], &counts[4], &counts[5], &counts[6]))
		return counts
	}
	assertUnchanged := func(before [7]int64) {
		t.Helper()
		if after := rowCounts(); before != after {
			t.Fatalf("preview or rejected capture wrote template, audit, or event rows: %v -> %v", before, after)
		}
	}
	preview := func(actor testworld.Actor, projectID string) configmodel.ProjectTemplateCapturePreview {
		t.Helper()
		result, err := repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForTest(actor), projectID)
		must(t, err)
		if result.ProjectID != projectID || len(result.PreviewHash) != 64 {
			t.Fatalf("capture preview is missing a source project or confirmation: %+v", result)
		}
		return result
	}
	renameView := func(projectID string, view viewsmodel.SavedView, name string) viewsmodel.SavedView {
		t.Helper()
		input := view.ViewInput
		input.Name = name
		updated, err := repo.Views.UpdateView(ctx, viewActor(owner), projectID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: input, Revision: view.SettingsRevision})
		must(t, err)
		return updated
	}
	rejectCreate := func(actor testworld.Actor, projectID, hash string) {
		t.Helper()
		before := rowCounts()
		_, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(actor), configmodel.CreateTemplateInput{
			ProjectID: projectID, Name: "应拒绝的确认", DraftOnly: true, CapturePreviewHash: hash,
		})
		requireDomainError(t, err, http.StatusConflict, "stale_template_capture_preview")
		assertUnchanged(before)
	}

	before := rowCounts()
	_, err = repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForTest(spaceMember), firstSource.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForTest(otherAdmin), secondSource.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForTest(foreign), firstSource.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	original := preview(owner, firstSource.ID)
	if original.SourceProjectConfigRevision != sourceConfig.Revision || original.Definition == nil ||
		original.Definition.Types[0].Name != "已发布的缺陷" || len(original.Configuration.Modules) != 1 ||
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
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
		ProjectID: firstSource.ID, DraftOnly: true, Name: "未确认的采集",
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_template_capture_preview")
	assertUnchanged(before)
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
		SpaceID: space.ID, DraftOnly: true, Name: "无项目的确认", CapturePreviewHash: original.PreviewHash,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_template_capture_preview")
	assertUnchanged(before)
	renameView(firstSource.ID, private, "仅改个人视图")
	if unchanged := preview(owner, firstSource.ID); unchanged.PreviewHash != original.PreviewHash {
		t.Fatal("irrelevant private view changes invalidated portable capture")
	}

	sourceConfig.Modules[0].Name = "保存前修改的导航"
	sourceConfig, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(owner), firstSource.ID, projectContent(sourceConfig))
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
	created, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
		ProjectID: firstSource.ID, Name: "来自项目的独立模板", DraftOnly: true, CapturePreviewHash: fresh.PreviewHash,
	})
	must(t, err)
	if created.Revision != 0 {
		t.Fatalf("confirmed capture did not create an independent draft: %+v", created)
	}
	draft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(owner), created.ID)
	must(t, err)
	if draft.ProjectID != firstSource.ID || draft.SourceProjectConfigRevision != fresh.SourceProjectConfigRevision ||
		!reflect.DeepEqual(draft.Configuration, fresh.Configuration) || !reflect.DeepEqual(draft.Definition, fresh.Definition) ||
		!reflect.DeepEqual(draft.SharedViews, fresh.SharedViews) {
		t.Fatalf("saved draft diverged from preview: draft=%+v preview=%+v", draft, fresh)
	}
	summaries, err := repo.Definition.TemplateDrafts(ctx, definitionActorForTest(owner))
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
	draft, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), created.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: "发布前只改模板名称",
	})
	must(t, err)
	// A template's definition has no revision of its own; the draft revision tracks edits.
	if draft.SourceProjectConfigRevision != fresh.SourceProjectConfigRevision || !reflect.DeepEqual(draft.Definition, fresh.Definition) ||
		!reflect.DeepEqual(draft.SharedViews, fresh.SharedViews) {
		t.Fatalf("editing a template without recapture changed its origin: %+v", draft)
	}
	published, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), created.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	if published.SourceProjectID != firstSource.ID || published.SourceProjectConfigRevision != fresh.SourceProjectConfigRevision {
		t.Fatalf("publication receipt lost its source: %+v", published)
	}
	first, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), created.ID, published.Revision)
	must(t, err)
	if first.SourceProjectID != firstSource.ID || first.SourceProjectConfigRevision != fresh.SourceProjectConfigRevision ||
		!reflect.DeepEqual(first.Configuration, fresh.Configuration) || !reflect.DeepEqual(first.Definition, fresh.Definition) ||
		!reflect.DeepEqual(first.SharedViews, fresh.SharedViews) {
		t.Fatalf("stored release did not preserve captured history: config changed=%v definition changed=%v views changed=%v",
			!reflect.DeepEqual(first.Configuration, fresh.Configuration), !reflect.DeepEqual(first.Definition, fresh.Definition),
			!reflect.DeepEqual(first.SharedViews, fresh.SharedViews))
	}
	memberRelease, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(spaceMember), created.ID, first.Revision)
	must(t, err)
	if memberRelease.SourceProjectID != "" || memberRelease.SourceProjectConfigRevision != 0 || memberRelease.Revision != first.Revision {
		t.Fatalf("ordinary template viewer could see internal provenance or lost release access: %+v", memberRelease)
	}
	_, err = repo.Definition.TemplateRelease(ctx, definitionActorForTest(foreign), created.ID, first.Revision)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")

	secondBefore := preview(owner, secondSource.ID)
	secondShared = renameView(secondSource.ID, secondShared, "重新采集时的视图")
	secondFresh := preview(owner, secondSource.ID)
	if secondBefore.SourceProjectConfigRevision != secondSourceConfig.Revision || secondFresh.SourceProjectConfigRevision != secondSourceConfig.Revision ||
		secondBefore.PreviewHash == secondFresh.PreviewHash {
		t.Fatal("recapture fixture had no independent change at the same revision")
	}
	sealedDraft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(owner), created.ID)
	must(t, err)
	recapture := configmodel.SaveProjectTemplateDraftInput{DraftRevision: sealedDraft.DraftRevision, ProjectID: secondSource.ID,
		Name: "同一模板的新来源", CapturePreviewHash: secondBefore.PreviewHash}
	before = rowCounts()
	missingHash, missingProject := recapture, recapture
	missingHash.CapturePreviewHash, missingProject.ProjectID = "", ""
	for _, invalid := range []configmodel.SaveProjectTemplateDraftInput{missingHash, missingProject} {
		_, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), created.ID, invalid)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_template_capture_preview")
		assertUnchanged(before)
	}
	_, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), created.ID, recapture)
	requireDomainError(t, err, http.StatusConflict, "stale_template_capture_preview")
	unchanged, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(owner), created.ID)
	must(t, err)
	if !reflect.DeepEqual(unchanged, sealedDraft) {
		t.Fatalf("rejected recapture modified the existing draft: %+v", unchanged)
	}
	assertUnchanged(before)
	recapture.CapturePreviewHash = secondFresh.PreviewHash
	secondDraft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), created.ID, recapture)
	must(t, err)
	if secondDraft.ProjectID != secondSource.ID || secondDraft.SourceProjectConfigRevision != secondFresh.SourceProjectConfigRevision ||
		secondDraft.DraftRevision != sealedDraft.DraftRevision+1 || len(secondDraft.SharedViews) != 1 || secondDraft.SharedViews[0].Name != secondShared.Name {
		t.Fatalf("confirmed recapture did not adopt the fresh source: %+v", secondDraft)
	}
	second, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), created.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: secondDraft.DraftRevision})
	must(t, err)
	if second.Revision != first.Revision+1 || second.SourceProjectID != secondSource.ID || second.SourceProjectConfigRevision != secondFresh.SourceProjectConfigRevision ||
		second.Definition == nil || second.Definition.Types[0].Name != "第二个项目定义" {
		t.Fatalf("new immutable release lost recapture provenance: %+v", second)
	}
	stillFirst, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), created.ID, first.Revision)
	must(t, err)
	if !reflect.DeepEqual(stillFirst, first) {
		t.Fatalf("recapture rewrote previous release provenance or snapshot: %+v", stillFirst)
	}
	firstAsOtherAdmin, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(otherAdmin), created.ID, first.Revision)
	must(t, err)
	secondAsOtherAdmin, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(otherAdmin), created.ID, second.Revision)
	must(t, err)
	if firstAsOtherAdmin.SourceProjectID != firstSource.ID || firstAsOtherAdmin.SourceProjectConfigRevision != first.SourceProjectConfigRevision ||
		secondAsOtherAdmin.SourceProjectID != "" || secondAsOtherAdmin.SourceProjectConfigRevision != 0 || secondAsOtherAdmin.Definition == nil {
		t.Fatalf("template administration exposed provenance without per-release source access: first=%+v second=%+v", firstAsOtherAdmin, secondAsOtherAdmin)
	}
	clone, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "使用采集首版的项目", SpaceID: space.ID,
		TemplateID: created.ID, TemplateRevision: first.Revision,
	})
	must(t, err)
	projectRecords, err := repo.ProjectRecords(ctx, workItemActor(owner), clone.ID)
	must(t, err)
	projectMembers, err := repo.Definition.ProjectMembers(ctx, definitionActorForTest(owner), clone.ID)
	must(t, err)
	if len(projectRecords) != 0 || len(projectMembers) != 1 {
		t.Fatalf("instantiation copied source records or members: records=%+v members=%+v", projectRecords, projectMembers)
	}
	builtin, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), "software", 1)
	must(t, err)
	if builtin.SourceProjectID != "" || builtin.SourceProjectConfigRevision != 0 {
		t.Fatalf("template with no source project reported provenance: %+v", builtin)
	}

	t.Run("source project deletion conceals provenance until restoration", func(t *testing.T) {
		ctx := t.Context()
		source, config, _ := newSource("可恢复的来源项目", "独立缺陷定义", "模板保留的共享视图")
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), source.ID, otherAdmin.MemberID, "admin")
		must(t, err)
		template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(otherAdmin), configmodel.CreateTemplateInput{
			ProjectID: source.ID, CapturePreviewHash: preview(otherAdmin, source.ID).PreviewHash, Name: "来源可恢复的模板", DraftOnly: true,
		})
		must(t, err)
		release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(otherAdmin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: 1})
		must(t, err)

		type captureProjection struct {
			draft   configmodel.ProjectTemplateDraft
			release configmodel.ProjectTemplateRelease
			summary configmodel.ProjectTemplateDraftSummary
		}
		read := func() captureProjection {
			t.Helper()
			draft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(otherAdmin), template.ID)
			must(t, err)
			preview, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(otherAdmin), template.ID, release.Revision)
			must(t, err)
			catalog, err := repo.Definition.TemplateDrafts(ctx, definitionActorForTest(otherAdmin))
			must(t, err)
			for _, summary := range catalog {
				if summary.ID == template.ID {
					return captureProjection{draft: draft, release: preview, summary: summary}
				}
			}
			t.Fatal("the draft catalog omitted the independently managed template")
			return captureProjection{}
		}
		before := read()
		if before.draft.ProjectID != source.ID || before.draft.SourceProjectConfigRevision != config.Revision ||
			before.release.SourceProjectID != source.ID || before.release.SourceProjectConfigRevision != config.Revision ||
			before.summary.ProjectID != source.ID || before.summary.SourceProjectConfigRevision != config.Revision ||
			before.draft.Definition == nil || before.release.Definition == nil || len(before.release.SharedViews) != 1 {
			t.Fatalf("active source provenance or portable template contents are missing: %+v", before)
		}

		deleted, err := repo.Definition.DeleteProject(ctx, definitionActorForTest(owner), source.ID, source.LifecycleRevision)
		must(t, err)
		concealed := before
		concealed.draft.ProjectID, concealed.draft.SourceProjectConfigRevision = "", 0
		concealed.release.SourceProjectID, concealed.release.SourceProjectConfigRevision = "", 0
		concealed.summary.ProjectID, concealed.summary.SourceProjectConfigRevision = "", 0
		if after := read(); !reflect.DeepEqual(after, concealed) {
			t.Fatalf("deleting the source disclosed provenance or changed portable template settings: %+v", after)
		}

		_, err = repo.Definition.RestoreProjectFromRecycleBin(ctx, definitionActorForTest(owner), source.ID, deleted.Revision)
		must(t, err)
		if restored := read(); !reflect.DeepEqual(restored, before) {
			t.Fatalf("restoring the source did not restore its authorized capture provenance: %+v", restored)
		}
	})

	t.Run("source project demotion redacts independent capture history", func(t *testing.T) {
		ctx := t.Context()
		independent, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(otherAdmin), configmodel.CreateTemplateInput{
			ProjectID: firstSource.ID, CapturePreviewHash: preview(otherAdmin, firstSource.ID).PreviewHash, Name: "独立另存后保留可移植配置", DraftOnly: true,
		})
		must(t, err)
		independentRelease, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(otherAdmin), independent.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: 1})
		must(t, err)
		priorDraft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(otherAdmin), independent.ID)
		must(t, err)
		priorRelease, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(otherAdmin), independent.ID, independentRelease.Revision)
		must(t, err)
		if priorDraft.ProjectID != firstSource.ID || priorDraft.SourceProjectConfigRevision != sourceConfig.Revision ||
			priorRelease.SourceProjectID != firstSource.ID || priorRelease.SourceProjectConfigRevision != sourceConfig.Revision ||
			priorDraft.Definition == nil || priorRelease.Definition == nil || len(priorRelease.SharedViews) != 1 {
			t.Fatalf("independent capture lacked source provenance or portable contents before demotion: draft=%+v release=%+v", priorDraft, priorRelease)
		}

		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), firstSource.ID, otherAdmin.MemberID, "editor")
		must(t, err)
		priorDraft.ProjectID, priorDraft.SourceProjectConfigRevision = "", 0
		priorRelease.SourceProjectID, priorRelease.SourceProjectConfigRevision = "", 0

		currentDraft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(otherAdmin), independent.ID)
		must(t, err)
		if !reflect.DeepEqual(currentDraft, priorDraft) {
			t.Fatalf("source demotion disclosed provenance or changed the portable draft: %+v", currentDraft)
		}
		currentRelease, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(otherAdmin), independent.ID, priorRelease.Revision)
		must(t, err)
		if !reflect.DeepEqual(currentRelease, priorRelease) {
			t.Fatalf("source demotion disclosed provenance or changed the portable release: %+v", currentRelease)
		}
		summaries, err := repo.Definition.TemplateDrafts(ctx, definitionActorForTest(otherAdmin))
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
