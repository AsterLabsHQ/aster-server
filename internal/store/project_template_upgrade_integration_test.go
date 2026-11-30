package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestBatchProjectTemplateUpgradeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.CreateSpace(ctx, admin, "批量升级部门")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, admin, space.ID, member.MemberID, "member")
	must(t, err)
	template, err := repo.CreateTemplate(ctx, admin, store.CreateTemplateInput{
		Name: "任务标准", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definition := store.ProjectDefinition{
		Types: []store.ProjectWorkItemType{{ID: "issue", Key: "issue", Name: "待办项",
			FieldBindings: []store.ProjectFieldBinding{{FieldID: "note"}}}},
		Fields: []store.ProjectField{{ID: "note", Key: "note", Name: "记录", Kind: "text"}},
	}
	release := func(base int64, definition store.ProjectDefinition) store.ProjectTemplateRelease {
		t.Helper()
		saved, err := repo.SaveTemplateDraft(ctx, admin, template.ID, store.SaveProjectTemplateDraftInput{
			DraftRevision: base, Name: template.Name, Definition: &definition,
		})
		must(t, err)
		release, err := repo.PublishTemplateDraft(ctx, admin, template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: saved.DraftRevision})
		must(t, err)
		return release
	}
	first := release(1, definition)
	newProject := func(name string) store.Project {
		t.Helper()
		project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
		})
		must(t, err)
		return project
	}
	local, clean, unselected := newProject("有本地修改"), newProject("直接升级"), newProject("明确不选")
	_, err = repo.SetProjectMember(ctx, admin, clean.ID, member.MemberID, "admin")
	must(t, err)
	candidates, err := repo.TemplateUpgradeProjects(ctx, member, template.ID)
	must(t, err)
	if len(candidates) != 1 || candidates[0].ProjectID != clean.ID {
		t.Fatalf("project administrator candidate scope: %+v", candidates)
	}
	current, err := repo.ProjectDefinitionDraft(ctx, admin, local.ID)
	must(t, err)
	current.Configuration.Types[0].Name = "项目自己定义的名称"
	saved, err := repo.SaveProjectDefinitionDraft(ctx, admin, local.ID, store.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: current.Configuration,
	})
	must(t, err)
	_, err = repo.PublishProjectDefinitionDraft(ctx, admin, local.ID, store.PublishProjectDefinitionDraftInput{
		Revision: saved.Revision, BaseProjectRevision: saved.BaseProjectRevision,
	})
	must(t, err)
	existing, err := repo.CreateRecord(ctx, admin, local.ID, store.CreateRecordInput{
		TypeID: "issue", Title: "已有工作项", Values: map[string]json.RawMessage{"note": json.RawMessage(`"历史记录"`)},
	}, "")
	must(t, err)

	definition.Types[0].Name = "模板更新后的名称"
	definition.Types[0].FieldBindings = nil
	definition.Fields = nil
	target := release(first.DraftRevision, definition)
	input := store.ProjectTemplateUpgradeInput{TemplateRevision: target.Revision,
		Projects: []store.ProjectTemplateUpgradeSelection{{ProjectID: local.ID}, {ProjectID: clean.ID}}}
	unauthorized, err := repo.PreviewTemplateUpgrade(ctx, member, template.ID, input)
	must(t, err)
	if unauthorized.Projects[0].Status != "blocked" || unauthorized.Projects[1].Status != "ready" {
		t.Fatalf("preview did not enforce per-project authorization: %+v", unauthorized)
	}
	preview, err := repo.PreviewTemplateUpgrade(ctx, admin, template.ID, input)
	must(t, err)
	if preview.Projects[0].Status != "conflicts" || preview.Projects[1].Status != "ready" ||
		!slices.ContainsFunc(preview.Projects[0].Changes, func(change store.ProjectTemplateUpgradeChange) bool {
			return change.ID == "definition.fields/note" && change.Protected
		}) {
		t.Fatalf("wrong upgrade preview: %+v", preview)
	}
	config, err := repo.Config(ctx, admin, clean.ID)
	must(t, err)
	_, err = repo.PublishConfig(ctx, admin, clean.ID, store.ProjectContentInput{
		Revision: config.Revision, Modules: []store.Module{{ID: "local-issue", TypeID: "issue", Name: "项目导航"}},
	})
	must(t, err)
	_, err = repo.ApplyTemplateUpgrade(ctx, admin, template.ID, store.ApplyProjectTemplateUpgradeInput{
		ProjectTemplateUpgradeInput: input, PreviewHash: preview.PreviewHash, PublishConflictFree: true,
	})
	requireDomainError(t, err, http.StatusConflict, "stale_template_upgrade_preview")

	preview, err = repo.PreviewTemplateUpgrade(ctx, admin, template.ID, input)
	must(t, err)
	applied, err := repo.ApplyTemplateUpgrade(ctx, admin, template.ID, store.ApplyProjectTemplateUpgradeInput{
		ProjectTemplateUpgradeInput: input, PreviewHash: preview.PreviewHash, PublishConflictFree: true,
	})
	must(t, err)
	if applied.Projects[0].Status != "drafted" || applied.Projects[1].Status != "published" {
		t.Fatalf("wrong upgrade results: %+v", applied)
	}
	checkVersion := func(project store.Project, want int64) {
		t.Helper()
		var have int64
		must(t, db.QueryRowContext(ctx, `SELECT template_revision FROM projects WHERE (tenant_id,id)=($1,$2)`,
			admin.TenantID, project.ID).Scan(&have))
		if have != want {
			t.Fatalf("project %s has template revision %d, want %d", project.ID, have, want)
		}
	}
	checkVersion(local, first.Revision)
	checkVersion(clean, target.Revision)
	checkVersion(unselected, first.Revision)
	localDraft, err := repo.ProjectDefinitionDraft(ctx, admin, local.ID)
	must(t, err)
	if localDraft.Configuration.Types[0].Name != "项目自己定义的名称" || len(localDraft.Configuration.Fields) != 1 {
		t.Fatalf("draft lost local values or the protected field: %+v", localDraft)
	}
	record, err := repo.Record(ctx, admin, local.ID, existing.ID)
	must(t, err)
	if record.Revision != existing.Revision || string(record.Values["note"]) != `"历史记录"` {
		t.Fatalf("upgrade modified the work item: %+v", record)
	}
	conflict := slices.IndexFunc(preview.Projects[0].Changes, func(change store.ProjectTemplateUpgradeChange) bool {
		return change.ID == "definition.types/issue" && change.Action == "conflict"
	})
	if conflict < 0 {
		t.Fatalf("type name conflict missing: %+v", preview.Projects[0].Changes)
	}
	input.Projects = []store.ProjectTemplateUpgradeSelection{{ProjectID: local.ID,
		Resolutions: map[string]string{preview.Projects[0].Changes[conflict].ID: "template"}}}
	preview, err = repo.PreviewTemplateUpgrade(ctx, admin, template.ID, input)
	must(t, err)
	applied, err = repo.ApplyTemplateUpgrade(ctx, admin, template.ID, store.ApplyProjectTemplateUpgradeInput{
		ProjectTemplateUpgradeInput: input, PreviewHash: preview.PreviewHash, PublishConflictFree: true,
	})
	must(t, err)
	if applied.Projects[0].Status != "published" {
		t.Fatalf("resolved project wasn't published: %+v", applied)
	}
	checkVersion(local, target.Revision)
	checkVersion(unselected, first.Revision)
}
