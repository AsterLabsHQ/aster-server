package store_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseSpaceTemplateImport(t *testing.T, db *sql.DB, repo *store.Store, owner, editor, viewer, foreign store.Principal) {
	t.Helper()
	ctx := t.Context()
	source, err := repo.CreateSpace(ctx, owner, "导入组件来源")
	must(t, err)
	target, err := repo.CreateSpace(ctx, owner, "导入组件目标")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, source.ID, editor.MemberID, "admin")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, target.ID, editor.MemberID, "admin")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, source.ID, viewer.MemberID, "member")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, target.ID, viewer.MemberID, "admin")
	must(t, err)

	definitions := sampleSpaceConfiguration()
	definitions.Revision = 1
	definitions.Rollups = []store.SpaceRollup{{ID: "related", Name: "相关需求数量", SourceTypeID: "bug", Operation: "count",
		Path: []store.SpaceRollupHop{{Kind: "relation", RelationID: "issue_requirement", Direction: "forward"}}}}
	base := publishAccessPolicyRelease(t, repo, owner, source.ID, definitions)
	template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "可导入缺陷模板", SpaceID: source.ID, SpaceReleaseRevision: base.Revision, DraftOnly: true,
	})
	must(t, err)
	v1, err := repo.PublishTemplateDraft(ctx, owner, template.ID, 1)
	must(t, err)
	definitions, err = repo.SpaceDraft(ctx, owner, source.ID)
	must(t, err)
	definitions.Types[0].Name = "只出现在新版的名称"
	base2 := publishAccessPolicyRelease(t, repo, owner, source.ID, definitions)
	next, err := repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, SpaceReleaseRevision: &base2.Revision,
	})
	must(t, err)
	_, err = repo.PublishTemplateDraft(ctx, owner, template.ID, next.DraftRevision)
	must(t, err)

	priority := base.Configuration.Fields[0]
	priority.ID = "target-priority"
	targetBase := publishAccessPolicyRelease(t, repo, owner, target.ID, store.SpaceConfiguration{
		Revision: 1, Fields: []store.SpaceField{priority, {ID: "evidence", Key: "evidence", Name: "本地评分", Kind: "number"}},
	})
	original, err := repo.SpaceDraft(ctx, owner, target.ID)
	must(t, err)
	existingProject, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "目标空间导入前的项目", SpaceID: target.ID, SpaceReleaseRevision: targetBase.Revision,
	})
	must(t, err)
	input := store.SpaceTemplateImportInput{
		SourceTemplateID: template.ID, SourceTemplateRevision: v1.Revision, ExpectedDraftRevision: original.Revision,
		Selections: []store.SpaceDefinitionRef{{Kind: "rollup", ID: "related"}},
	}
	_, err = repo.PreviewSpaceTemplateImport(ctx, viewer, target.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.PreviewSpaceTemplateImport(ctx, foreign, target.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	blocked, err := repo.PreviewSpaceTemplateImport(ctx, editor, target.ID, input)
	must(t, err)
	if blocked.CanImport || blocked.PreviewHash != "" || len(blocked.Items) != 11 {
		t.Fatalf("unexpected plan or dependency closure: %+v", blocked)
	}
	if !slices.ContainsFunc(blocked.Items, func(item store.SpaceTemplateImportItem) bool {
		return item.Kind == "field" && item.ID == "evidence" && item.Action == "conflict" && item.ConflictReason == "id_in_use" && !item.Selected
	}) || !slices.ContainsFunc(blocked.Items, func(item store.SpaceTemplateImportItem) bool {
		return item.Kind == "field" && item.ID == "priority" && item.Action == "reuse" && item.TargetID == "target-priority"
	}) {
		t.Fatalf("missing conflicting field or equivalent target definition: %+v", blocked.Items)
	}
	unchanged, err := repo.SpaceDraft(ctx, editor, target.ID)
	must(t, err)
	if !reflect.DeepEqual(unchanged, original) {
		t.Fatal("preview modified the target draft")
	}
	input.Renames = []store.SpaceTemplateImportRename{{
		SpaceDefinitionRef: store.SpaceDefinitionRef{Kind: "field", ID: "evidence"},
		TargetKey:          "imported-evidence", TargetName: "导入验证意见",
	}}
	preview, err := repo.PreviewSpaceTemplateImport(ctx, editor, target.ID, input)
	must(t, err)
	again, err := repo.PreviewSpaceTemplateImport(ctx, editor, target.ID, input)
	must(t, err)
	if !preview.CanImport || len(preview.PreviewHash) != 64 || preview.PreviewHash != again.PreviewHash ||
		preview.SourceTemplateRevision != v1.Revision || preview.SourceSpaceReleaseRevision != base.Revision {
		t.Fatalf("appliable preview is nondeterministic or uses the latest source: %+v", preview)
	}
	if !slices.ContainsFunc(preview.Items, func(item store.SpaceTemplateImportItem) bool {
		return item.Kind == "type" && item.ID == "bug" && item.Name == "缺陷"
	}) {
		t.Fatalf("historical type was replaced by the latest template: %+v", preview.Items)
	}
	_, err = repo.ImportSpaceTemplate(ctx, editor, target.ID, input, strings.Repeat("0", 64))
	requireDomainError(t, err, http.StatusConflict, "stale_space_template_import_preview")
	_, err = repo.SetSpaceMember(ctx, owner, target.ID, editor.MemberID, "member")
	must(t, err)
	_, err = repo.ImportSpaceTemplate(ctx, editor, target.ID, input, preview.PreviewHash)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.SetSpaceMember(ctx, owner, target.ID, editor.MemberID, "admin")
	must(t, err)
	assertSpaceTemplateImportRollback(t, db, repo, editor, target.ID, input, preview.PreviewHash)

	type attempt struct {
		draft store.SpaceConfiguration
		err   error
	}
	start := make(chan struct{})
	attempts := make(chan attempt, 2)
	for range 2 {
		go func() {
			<-start
			draft, err := repo.ImportSpaceTemplate(ctx, editor, target.ID, input, preview.PreviewHash)
			attempts <- attempt{draft, err}
		}()
	}
	close(start)
	first, second := <-attempts, <-attempts
	if first.err != nil {
		first, second = second, first
	}
	must(t, first.err)
	requireDomainError(t, second.err, http.StatusConflict, "stale_space_draft_revision")
	saved := first.draft
	if saved.Revision != original.Revision+1 || len(saved.Types) != 2 || len(saved.Fields) != 3 ||
		saved.Fields[1].ID != "evidence" || saved.Fields[1].Kind != "number" {
		t.Fatalf("import replaced existing definitions or saved wrong revision: %+v", saved)
	}
	imported := saved.Fields[2]
	if imported.Key != "imported-evidence" || imported.ID == "evidence" || imported.Name != "导入验证意见" ||
		saved.Types[0].FieldBindings[0].FieldID != "target-priority" || saved.Types[0].FieldBindings[1].FieldID != imported.ID ||
		saved.Forms[0].Fields[0].FieldID != imported.ID || saved.Relations[0].TargetFieldID != "target-priority" ||
		saved.Rollups[0].Path[0].RelationID != saved.Relations[0].ID {
		t.Fatalf("import failed to remap references: %+v", saved)
	}
	releases, err := repo.SpaceReleases(ctx, editor, target.ID)
	must(t, err)
	if len(releases) != 1 || releases[0].Revision != targetBase.Revision {
		t.Fatalf("import published a release unexpectedly: %+v", releases)
	}
	var events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_config_outbox WHERE tenant_id = $1 AND space_id = $2
		AND event_type = 'space.config_template_imported' AND payload->'data'->>'sourceTemplateId' = $3`,
		editor.TenantID, target.ID, template.ID).Scan(&events))
	if events != 1 {
		t.Fatalf("want one committed source event, got %d", events)
	}
	input.ExpectedDraftRevision = saved.Revision
	reuse, err := repo.PreviewSpaceTemplateImport(ctx, editor, target.ID, input)
	must(t, err)
	if !reuse.CanImport || slices.ContainsFunc(reuse.Items, func(item store.SpaceTemplateImportItem) bool { return item.Action != "reuse" }) {
		t.Fatalf("same resolved import is not reusable: %+v", reuse)
	}
	repeated, err := repo.ImportSpaceTemplate(ctx, editor, target.ID, input, reuse.PreviewHash)
	must(t, err)
	if repeated.Revision != saved.Revision {
		t.Fatalf("equivalent import advanced revision: %+v", repeated)
	}
	release, err := repo.PublishSpaceDraft(ctx, editor, target.ID, saved.Revision)
	must(t, err)
	old, err := repo.Config(ctx, owner, existingProject.ID)
	must(t, err)
	if old.SpaceReleaseRevision != targetBase.Revision || len(old.Types) != 0 {
		t.Fatalf("existing project configuration was changed: %+v", old)
	}
	newProject, err := repo.CreateProject(ctx, editor, store.CreateProjectInput{
		Name: "使用导入配置的新项目", SpaceID: target.ID, SpaceReleaseRevision: release.Revision,
	})
	must(t, err)
	record, err := repo.CreateRecord(ctx, editor, newProject.ID, store.CreateRecordInput{TypeID: "bug", Title: "新增缺陷"}, "")
	must(t, err)
	if string(record.Values["target-priority"]) != `"urgent"` {
		t.Fatalf("rewritten shared field and default failed at runtime: %+v", record)
	}
	current, err := repo.TemplateRelease(ctx, owner, template.ID, v1.Revision)
	must(t, err)
	if !reflect.DeepEqual(current.SpaceConfiguration, v1.SpaceConfiguration) {
		t.Fatal("import altered the immutable source")
	}
}

func assertSpaceTemplateImportRollback(t *testing.T, db *sql.DB, repo *store.Store, actor store.Principal, targetID string, input store.SpaceTemplateImportInput, hash string) {
	t.Helper()
	ctx := t.Context()
	before, err := repo.SpaceDraft(ctx, actor, targetID)
	must(t, err)
	_, err = db.ExecContext(ctx, `ALTER TABLE space_config_audit_events ADD CONSTRAINT reject_template_import
		CHECK (event_type <> 'space.config_template_imported') NOT VALID`)
	must(t, err)
	_, applyErr := repo.ImportSpaceTemplate(ctx, actor, targetID, input, hash)
	_, err = db.ExecContext(ctx, `ALTER TABLE space_config_audit_events DROP CONSTRAINT reject_template_import`)
	must(t, err)
	if applyErr == nil {
		t.Fatal("audit write failure unexpectedly committed the import")
	}
	after, err := repo.SpaceDraft(ctx, actor, targetID)
	must(t, err)
	beforeJSON, err := json.Marshal(before)
	must(t, err)
	afterJSON, err := json.Marshal(after)
	must(t, err)
	if string(beforeJSON) != string(afterJSON) {
		t.Fatal("failed import did not roll back the target draft")
	}
}
