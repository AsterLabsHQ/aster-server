package store_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"ones.local/backend/internal/store"
)

func exerciseProjectSpaceRelease(t *testing.T, db *sql.DB, repo *store.Store, actor, editor store.Principal, legacyID string) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.CreateSpace(ctx, actor, "采用空间版本")
	must(t, err)
	spaceDraft, err := repo.SpaceDraft(ctx, actor, space.ID)
	must(t, err)
	input := sampleSpaceConfiguration()
	input.Revision = spaceDraft.Revision
	input.Types = append(input.Types, store.SpaceType{ID: "task", Key: "task", Name: "任务", IsTask: true})
	publish := func(spaceID string, draft store.SpaceConfiguration) store.SpaceRelease {
		t.Helper()
		saved, err := repo.SaveSpaceDraft(ctx, actor, spaceID, draft)
		must(t, err)
		release, err := repo.PublishSpaceDraft(ctx, actor, spaceID, saved.Revision)
		must(t, err)
		return release
	}
	first := publish(space.ID, input)
	project, err := repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: "存量项目 A", SpaceID: space.ID})
	must(t, err)
	preview, err := repo.PreviewProjectSpaceRelease(ctx, actor, project.ID, first.Revision)
	must(t, err)
	if preview.SpaceID != space.ID || preview.ProjectRevision != 1 || preview.CurrentSpaceReleaseRevision != 0 ||
		preview.TargetSpaceReleaseRevision != 1 || !slices.Equal(preview.AddedTypeIDs, []string{"bug", "requirement", "task"}) ||
		preview.Issues == nil || len(preview.Issues) != 0 || preview.UpdatedTypeIDs == nil || preview.RemovedTypeIDs == nil {
		t.Fatalf("wrong first adoption preview: %+v", preview)
	}
	config, err := repo.AdoptProjectSpaceRelease(ctx, actor, project.ID, preview.ProjectRevision, first.Revision)
	must(t, err)
	if config.Revision != 2 || config.SpaceReleaseRevision != first.Revision || len(config.Types[0].Fields) != 2 || len(config.Relations) != 1 {
		t.Fatalf("adoption did not materialize the release definitions: %+v", config)
	}
	noChange, err := repo.AdoptProjectSpaceRelease(ctx, actor, project.ID, config.Revision, first.Revision)
	must(t, err)
	if noChange.Revision != config.Revision {
		t.Fatalf("no-op adoption created a new revision: %+v", noChange)
	}
	_, err = repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: "缺少空间", SpaceReleaseRevision: first.Revision})
	requireSpaceError(t, err, http.StatusBadRequest, "invalid_space_release_selection")
	_, err = repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: "来源冲突", SpaceID: space.ID, TemplateID: "blank", SpaceReleaseRevision: first.Revision})
	requireSpaceError(t, err, http.StatusBadRequest, "invalid_space_release_selection")
	projectB, err := repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: "从版本建项 B", SpaceID: space.ID, SpaceReleaseRevision: first.Revision})
	must(t, err)
	configB, err := repo.Config(ctx, actor, projectB.ID)
	must(t, err)
	if configB.Revision != 1 || configB.SpaceReleaseRevision != first.Revision || len(configB.Modules) != 0 {
		t.Fatalf("create from release did not initialize the adopted config: %+v", configB)
	}
	forged := config
	forged.SpaceReleaseRevision++
	_, err = repo.PublishConfig(ctx, actor, project.ID, forged)
	requireSpaceError(t, err, http.StatusConflict, "space_release_revision_managed")
	forged = config
	forged.Types = slices.Clone(config.Types)
	forged.Types[0].Name = "本地篡改空间定义"
	_, err = repo.PublishConfig(ctx, actor, project.ID, forged)
	requireSpaceError(t, err, http.StatusConflict, "project_config_managed_by_space")
	forged = config
	forged.Relations = []store.Relation{}
	_, err = repo.PublishConfig(ctx, actor, project.ID, forged)
	requireSpaceError(t, err, http.StatusConflict, "project_config_managed_by_space")

	columnNames := []string{"evidence"}
	shared, err := repo.CreateView(ctx, actor, project.ID, store.ViewInput{Name: "验证列视图", TypeID: "bug", Mode: "list", Visibility: "shared", Columns: &columnNames})
	must(t, err)
	_, err = repo.SetProjectMember(ctx, actor, project.ID, editor.MemberID, "admin")
	must(t, err)
	private, err := repo.CreateView(ctx, editor, project.ID, store.ViewInput{Name: "个人验证笔记", TypeID: "bug", Mode: "list", Visibility: "private", Columns: &columnNames})
	must(t, err)
	ownerPrivate, err := repo.CreateView(ctx, actor, project.ID, store.ViewInput{Name: "管理员私人验证笔记", TypeID: "bug", Mode: "list", Visibility: "private", Columns: &columnNames})
	must(t, err)
	_, err = repo.PreviewProjectSpaceRelease(ctx, editor, project.ID, first.Revision)
	requireSpaceError(t, err, http.StatusNotFound, "space_not_found")
	config.SpaceReleaseRevision = 0
	config.Modules = []store.Module{{ID: "bugs", TypeID: "bug", Name: "问题处理", DefaultViewID: shared.ID}}
	config.TaskTemplates = []store.TaskTemplate{{ID: "triage", Name: "任务分解", ParentTypeID: "bug",
		Items: []store.TaskTemplateItem{{ID: "verify", TypeID: "task", Title: "复核"}}}}
	config, err = repo.PublishConfig(ctx, actor, project.ID, config)
	must(t, err)
	if config.SpaceReleaseRevision != first.Revision {
		t.Fatalf("local module publish silently changed the adoption: %+v", config)
	}
	old, err := repo.CreateRecord(ctx, actor, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "旧实例", Values: map[string]json.RawMessage{
		"priority": json.RawMessage(`"urgent"`), "evidence": json.RawMessage(`"既有验证意见"`),
	}}, "")
	must(t, err)

	secondInput, err := repo.SpaceDraft(ctx, actor, space.ID)
	must(t, err)
	secondInput.Types[0].Name = "缺陷 v2"
	secondInput.Types[0].FieldBindings = secondInput.Types[0].FieldBindings[:1]
	secondInput.Types = append(secondInput.Types, store.SpaceType{ID: "note", Key: "note", Name: "记录"})
	secondInput.Workflows[0].Statuses[0].Name = "v2 待处理"
	secondInput.Workflows[1].Transitions[0].FormID = ""
	secondInput.Forms = []store.SpaceForm{}
	second := publish(space.ID, secondInput)
	preview, err = repo.PreviewProjectSpaceRelease(ctx, actor, project.ID, second.Revision)
	must(t, err)
	if !slices.Equal(preview.AddedTypeIDs, []string{"note"}) || !slices.Equal(preview.UpdatedTypeIDs, []string{"bug"}) ||
		!hasReleaseIssue(preview, "project_view_incompatible_with_space_release") || hasReleaseIssue(preview, "field_in_use") {
		t.Fatalf("adopt preview missed a shared view or blocked a pinned historical field: %+v", preview)
	}
	_, err = repo.AdoptProjectSpaceRelease(ctx, actor, project.ID, preview.ProjectRevision, second.Revision)
	requireSpaceError(t, err, http.StatusConflict, "project_view_incompatible_with_space_release")
	config.Modules[0].DefaultViewID = ""
	config, err = repo.PublishConfig(ctx, actor, project.ID, config)
	must(t, err)
	must(t, repo.DeleteView(ctx, actor, project.ID, shared.ID, shared.Revision))
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_adoption_test_event
		CHECK (event_type <> 'project.space_release_adopted') NOT VALID`)
	must(t, err)
	_, adoptErr := repo.AdoptProjectSpaceRelease(ctx, actor, project.ID, config.Revision, second.Revision)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_adoption_test_event`)
	must(t, err)
	if adoptErr == nil {
		t.Fatal("forced failure allowed adoption without the event")
	}
	unchanged, err := repo.Config(ctx, actor, project.ID)
	must(t, err)
	if unchanged.SpaceReleaseRevision != first.Revision || unchanged.Revision != config.Revision || len(unchanged.Types[0].Fields) != 2 {
		t.Fatalf("failed adoption changed live configuration: %+v", unchanged)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := repo.AdoptProjectSpaceRelease(ctx, actor, project.ID, config.Revision, second.Revision)
			results <- err
		}()
	}
	a, b := <-results, <-results
	if a == nil {
		requireSpaceError(t, b, http.StatusConflict, "stale_config_revision")
	} else {
		must(t, b)
		requireSpaceError(t, a, http.StatusConflict, "stale_config_revision")
	}
	config, err = repo.Config(ctx, actor, project.ID)
	must(t, err)
	if config.SpaceReleaseRevision != second.Revision || len(config.Types[0].Fields) != 1 || len(config.Modules) != 1 || len(config.TaskTemplates) != 1 {
		t.Fatalf("wrong successful adoption schema or local settings: %+v", config)
	}
	views, err := repo.Views(ctx, editor, project.ID)
	must(t, err)
	if len(views) != 1 || views[0].ID != private.ID || !views[0].Stale {
		t.Fatalf("adoption removed or exposed another member’s private view: %+v", views)
	}
	views, err = repo.Views(ctx, actor, project.ID)
	must(t, err)
	if len(views) != 1 || views[0].ID != ownerPrivate.ID || !views[0].Stale {
		t.Fatalf("the adopter's own private view did not remain available: %+v", views)
	}
	workspace, err := repo.Workspace(ctx, actor, project.ID)
	must(t, err)
	if len(workspace.Records) != 1 || workspace.Records[0].ID != old.ID || workspace.Records[0].Revision != old.Revision ||
		workspace.Records[0].Workflow.Statuses[0].Name != old.Workflow.Statuses[0].Name || string(workspace.Records[0].Values["evidence"]) != `"既有验证意见"` {
		t.Fatalf("adoption rewrote a pinned record: %+v", workspace.Records)
	}
	configB, err = repo.Config(ctx, actor, projectB.ID)
	must(t, err)
	if configB.SpaceReleaseRevision != first.Revision || len(configB.Types[0].Fields) != 2 {
		t.Fatalf("one project adoption changed another project's version: %+v", configB)
	}
	var eventCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id = $2
		AND event_type = 'project.space_release_adopted'`, actor.TenantID, project.ID).Scan(&eventCount))
	if eventCount != 2 {
		t.Fatalf("expected exactly one event for each successful adoption, got %d", eventCount)
	}
	incompatible, err := repo.SpaceDraft(ctx, actor, space.ID)
	must(t, err)
	incompatible.Types[0].FieldBindings = append(incompatible.Types[0].FieldBindings, store.SpaceFieldBinding{FieldID: "evidence"})
	incompatible.Fields[1].Kind = "boolean"
	third := publish(space.ID, incompatible)
	preview, err = repo.PreviewProjectSpaceRelease(ctx, actor, project.ID, third.Revision)
	must(t, err)
	if !hasReleaseIssue(preview, "historical_field_incompatible") {
		t.Fatalf("reintroducing a field with a different kind bypassed its prior data: %+v", preview)
	}
	removeType, err := repo.SpaceDraft(ctx, actor, space.ID)
	must(t, err)
	removeType.Types = removeType.Types[1:]
	removeType.Relations = []store.Relation{}
	fourth := publish(space.ID, removeType)
	preview, err = repo.PreviewProjectSpaceRelease(ctx, actor, project.ID, fourth.Revision)
	must(t, err)
	if !hasReleaseIssue(preview, "type_in_use") || !hasReleaseIssue(preview, "invalid_module") || !slices.Equal(preview.RemovedTypeIDs, []string{"bug"}) {
		t.Fatalf("removing an adopted type did not safeguard records and local modules: %+v", preview)
	}

	foreignSpace, err := repo.CreateSpace(ctx, actor, "另一个空间")
	must(t, err)
	foreignDraft, err := repo.SpaceDraft(ctx, actor, foreignSpace.ID)
	must(t, err)
	foreign := publish(foreignSpace.ID, foreignDraft)
	foreignProject, err := repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: "其他空间项目", SpaceID: foreignSpace.ID})
	must(t, err)
	_, err = repo.PreviewProjectSpaceRelease(ctx, actor, foreignProject.ID, second.Revision)
	requireSpaceError(t, err, http.StatusNotFound, "space_release_not_found")
	_, err = db.ExecContext(ctx, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, space_id, space_release_revision)
		VALUES ($1, $2, 99, '{}', $3, $4)`, actor.TenantID, project.ID, foreignSpace.ID, foreign.Revision)
	var fk *pgconn.PgError
	if !errors.As(err, &fk) || fk.Code != "23503" || fk.ConstraintName != "project_config_owned_space_fk" {
		t.Fatalf("foreign space supplied an adopted release: %v", err)
	}
	legacyDraft, err := repo.SpaceDraft(ctx, actor, legacyID)
	must(t, err)
	legacyDraft.Types = []store.SpaceType{{ID: "new-type", Key: "type", Name: "不同类型标识"}}
	legacy := publish(legacyID, legacyDraft)
	preview, err = repo.PreviewProjectSpaceRelease(ctx, actor, legacyID, legacy.Revision)
	must(t, err)
	if !hasReleaseIssue(preview, "type_key_reused") || !slices.Equal(preview.RemovedTypeIDs, []string{"type"}) {
		t.Fatalf("legacy ID collision could not be diagnosed by preview: %+v", preview)
	}
}

func hasReleaseIssue(preview store.ProjectSpaceReleasePreview, code string) bool {
	return slices.ContainsFunc(preview.Issues, func(issue store.ProjectSpaceReleaseIssue) bool { return issue.Code == code })
}

func exerciseReintroducedField(t *testing.T, repo *store.Store, actor store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.CreateSpace(ctx, actor, "历史字段后补")
	must(t, err)
	draft, err := repo.SpaceDraft(ctx, actor, space.ID)
	must(t, err)
	const typeID, fieldID = "ticket", "verification"
	draft.Types = []store.SpaceType{{ID: typeID, Key: "ticket", Name: "请求"}}
	publish := func(draft store.SpaceConfiguration) store.SpaceRelease {
		t.Helper()
		saved, err := repo.SaveSpaceDraft(ctx, actor, space.ID, draft)
		must(t, err)
		release, err := repo.PublishSpaceDraft(ctx, actor, space.ID, saved.Revision)
		must(t, err)
		return release
	}
	first := publish(draft)
	project, err := repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: "历史字段后补测试", SpaceID: space.ID, SpaceReleaseRevision: first.Revision})
	must(t, err)
	record, err := repo.CreateRecord(ctx, actor, project.ID, store.CreateRecordInput{TypeID: typeID, Title: "先于字段创建"}, "")
	must(t, err)
	archived, err := repo.CreateRecord(ctx, actor, project.ID, store.CreateRecordInput{TypeID: typeID, Title: "已归档且尚未填写字段"}, "")
	must(t, err)
	_, err = repo.SetRecordArchived(ctx, actor, project.ID, archived.ID, archived.Revision, true)
	must(t, err)
	draft, err = repo.SpaceDraft(ctx, actor, space.ID)
	must(t, err)
	draft.Fields = []store.SpaceField{{ID: fieldID, Key: "verification", Name: "验证结果", Kind: "select",
		Options: []store.Option{{ID: "passed", Label: "通过"}, {ID: "failed", Label: "未通过"}}}}
	draft.Types[0].FieldBindings = []store.SpaceFieldBinding{{FieldID: fieldID}}
	second := publish(draft)
	config, err := repo.AdoptProjectSpaceRelease(ctx, actor, project.ID, 1, second.Revision)
	must(t, err)
	record, err = repo.UpdateRecord(ctx, actor, project.ID, record.ID, store.UpdateRecordInput{Revision: record.Revision,
		Values: map[string]json.RawMessage{fieldID: json.RawMessage(`"passed"`)}})
	must(t, err)
	draft, err = repo.SpaceDraft(ctx, actor, space.ID)
	must(t, err)
	draft.Types[0].FieldBindings = []store.SpaceFieldBinding{}
	third := publish(draft)
	config, err = repo.AdoptProjectSpaceRelease(ctx, actor, project.ID, config.Revision, third.Revision)
	must(t, err)
	for _, test := range []struct {
		name   string
		change func(*store.SpaceField)
	}{
		{"changed kind", func(field *store.SpaceField) { field.Kind, field.Options = "boolean", nil }},
		{"removed option", func(field *store.SpaceField) { field.Options = []store.Option{{ID: "failed", Label: "未通过"}} }},
		{"changed key", func(field *store.SpaceField) { field.Key = "different_key" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			input, err := repo.SpaceDraft(ctx, actor, space.ID)
			must(t, err)
			input.Types[0].FieldBindings = []store.SpaceFieldBinding{{FieldID: fieldID}}
			input.Fields = slices.Clone(draft.Fields)
			test.change(&input.Fields[0])
			release := publish(input)
			preview, err := repo.PreviewProjectSpaceRelease(ctx, actor, project.ID, release.Revision)
			must(t, err)
			if !hasReleaseIssue(preview, "historical_field_incompatible") {
				t.Fatalf("incompatible field rebind bypassed existing record %s: %+v", record.ID, preview)
			}
			_, err = repo.AdoptProjectSpaceRelease(ctx, actor, project.ID, config.Revision, release.Revision)
			requireSpaceError(t, err, http.StatusConflict, "historical_field_incompatible")
		})
	}
	input, err := repo.SpaceDraft(ctx, actor, space.ID)
	must(t, err)
	input.Fields = draft.Fields
	input.Types[0].FieldBindings = []store.SpaceFieldBinding{{FieldID: fieldID, Required: true}}
	newRequired := publish(input)
	preview, err := repo.PreviewProjectSpaceRelease(ctx, actor, project.ID, newRequired.Revision)
	must(t, err)
	if !hasReleaseIssue(preview, "required_field_has_missing_values") || hasReleaseIssue(preview, "historical_field_incompatible") {
		t.Fatalf("the archived record's missing field should prevent a newly required binding: %+v", preview)
	}
}
