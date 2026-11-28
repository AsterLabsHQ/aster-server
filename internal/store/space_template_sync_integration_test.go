package store_test

import (
	"database/sql"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"ones.local/backend/internal/store"
)

func exerciseSpaceTemplateSync(t *testing.T, db *sql.DB, repo *store.Store, owner, editor, viewer, foreign store.Principal) {
	t.Helper()
	ctx := t.Context()
	source, err := repo.CreateSpace(ctx, owner, "持续联动来源")
	must(t, err)
	target, err := repo.CreateSpace(ctx, owner, "持续联动目标")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, source.ID, editor.MemberID, "admin")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, target.ID, editor.MemberID, "admin")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, source.ID, viewer.MemberID, "member")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, target.ID, viewer.MemberID, "admin")
	must(t, err)

	sourceDefinitions := store.SpaceConfiguration{
		Revision: 1,
		Types: []store.SpaceType{{ID: "delivery", Key: "delivery", Name: "原始交付",
			FieldBindings: []store.SpaceFieldBinding{{FieldID: "summary"}, {FieldID: "tracking"}}}},
		Fields: []store.SpaceField{{ID: "summary", Key: "summary", Name: "交付摘要", Kind: "text"},
			{ID: "tracking", Key: "tracking", Name: "跟踪信息", Kind: "text"}},
	}
	release := publishAccessPolicyRelease(t, repo, owner, source.ID, sourceDefinitions)
	template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "可跟随交付模板", SpaceID: source.ID, SpaceReleaseRevision: release.Revision, DraftOnly: true,
	})
	must(t, err)
	v1, err := repo.PublishTemplateDraft(ctx, owner, template.ID, 1)
	must(t, err)
	verifyLinkedRenameDigest(t, repo, owner, v1)
	oldTarget, err := repo.SaveSpaceDraft(ctx, owner, target.ID, store.SpaceConfiguration{
		Revision: 1, Fields: []store.SpaceField{{ID: "review", Key: "review", Name: "本地评分", Kind: "number"}},
	})
	must(t, err)

	input := store.SpaceTemplateImportInput{
		SourceTemplateID: template.ID, SourceTemplateRevision: v1.Revision, ExpectedDraftRevision: oldTarget.Revision,
		Selections: []store.SpaceDefinitionRef{{Kind: "type", ID: "delivery"}}, FollowSource: true,
	}
	_, err = repo.PreviewSpaceTemplateImport(ctx, viewer, target.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.PreviewSpaceTemplateImport(ctx, foreign, target.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	linkPlan, err := repo.PreviewSpaceTemplateImport(ctx, editor, target.ID, input)
	must(t, err)
	if !linkPlan.CanImport || !linkPlan.FollowSource || linkPlan.PreviewHash == "" || len(linkPlan.Items) != 3 {
		t.Fatalf("linked import preview could not resolve the dependency closure: %+v", linkPlan)
	}
	unlinkedInput := input
	unlinkedInput.FollowSource = false
	unlinkedPlan, err := repo.PreviewSpaceTemplateImport(ctx, editor, target.ID, unlinkedInput)
	must(t, err)
	_, err = repo.ImportSpaceTemplate(ctx, editor, target.ID, input, unlinkedPlan.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_space_template_import_preview")
	_, err = repo.ImportSpaceTemplate(ctx, owner, target.ID, input, linkPlan.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_space_template_import_preview")
	linkedDraft, err := repo.ImportSpaceTemplate(ctx, editor, target.ID, input, linkPlan.PreviewHash)
	must(t, err)
	link := checkSpaceTemplateSyncLink(t, repo, owner, target.ID, "current", 1, 1)
	if link.SourceSpaceID != source.ID || link.TargetSpaceID != target.ID || link.SourceTemplateID != template.ID ||
		link.SourceTemplateName != template.Name || !reflect.DeepEqual(link.Selections, input.Selections) {
		t.Fatalf("returned link has incorrect provenance: %+v", link)
	}
	duplicate := input
	duplicate.ExpectedDraftRevision = linkedDraft.Revision
	duplicatePlan, err := repo.PreviewSpaceTemplateImport(ctx, editor, target.ID, duplicate)
	must(t, err)
	if duplicatePlan.CanImport || duplicatePlan.ValidationIssue == nil || duplicatePlan.ValidationIssue.Code != "space_template_sync_component_owned" {
		t.Fatalf("existing ownership should prevent a second link: %+v", duplicatePlan)
	}
	linkedDraft.Types[0].Name = "试图手动修改联动类型"
	_, err = repo.SaveSpaceDraft(ctx, owner, target.ID, linkedDraft)
	requireDomainError(t, err, http.StatusConflict, "space_template_sync_definition_locked")
	initialTargetRelease, err := repo.PublishSpaceDraft(ctx, owner, target.ID, linkedDraft.Revision)
	must(t, err)
	// Link authority survives the departure of the original actor.
	must(t, repo.RemoveSpaceMember(ctx, owner, source.ID, editor.MemberID))
	must(t, repo.RemoveSpaceMember(ctx, owner, target.ID, editor.MemberID))

	v2 := publishSpaceSyncVersion(t, repo, owner, source.ID, v1, func(current *store.SpaceConfiguration) {
		current.Types[0].Name = "联动新版交付"
		current.Types[0].FieldBindings[1].FieldID = "review"
		current.Fields = append(current.Fields, store.SpaceField{ID: "review", Key: "review", Name: "交付审阅", Kind: "text"})
	})
	checkSpaceTemplateSyncLink(t, repo, owner, target.ID, "pending", 1, 2)
	runSpaceTemplateSync(t, repo, true)
	blocked := checkSpaceTemplateSyncLink(t, repo, owner, target.ID, "blocked", 1, 2)
	if blocked.LastIssue == nil || blocked.LastIssue.Code != "space_template_sync_conflict" {
		t.Fatalf("worker did not explain the collision: %+v", blocked)
	}
	runSpaceTemplateSync(t, repo, false)
	beforeRetry, err := repo.SpaceDraft(ctx, owner, target.ID)
	must(t, err)
	if beforeRetry.Revision != linkedDraft.Revision || beforeRetry.Types[0].Name != "原始交付" {
		t.Fatalf("blocked sync changed the target draft: %+v", beforeRetry)
	}
	beforeRetry.Fields = slices.DeleteFunc(beforeRetry.Fields, func(field store.SpaceField) bool { return field.ID == "review" })
	beforeRetry.Fields = append(beforeRetry.Fields, store.SpaceField{ID: "notes", Key: "notes", Name: "本地草稿笔记", Kind: "text"})
	dirtyDraft, err := repo.SaveSpaceDraft(ctx, owner, target.ID, beforeRetry)
	must(t, err)
	checkSpaceTemplateSyncLink(t, repo, owner, target.ID, "pending", 1, 2)
	runSpaceTemplateSync(t, repo, true)
	checkSpaceTemplateSyncLink(t, repo, owner, target.ID, "current", 2, 2)
	followedV2, err := repo.SpaceDraft(ctx, owner, target.ID)
	must(t, err)
	if followedV2.Revision != dirtyDraft.Revision+1 || followedV2.Types[0].Name != "联动新版交付" ||
		slices.ContainsFunc(followedV2.Fields, func(field store.SpaceField) bool { return field.ID == "tracking" }) ||
		!slices.ContainsFunc(followedV2.Fields, func(field store.SpaceField) bool { return field.ID == "notes" }) ||
		!slices.ContainsFunc(followedV2.Fields, func(field store.SpaceField) bool { return field.ID == "review" && field.Kind == "text" }) {
		t.Fatalf("sync did not update the dependency closure while preserving local changes: %+v", followedV2)
	}
	targetReleases, err := repo.SpaceReleases(ctx, owner, target.ID)
	must(t, err)
	if len(targetReleases) != 1 || targetReleases[0].Revision != initialTargetRelease.Revision {
		t.Fatalf("dirty local draft was published by the worker: %+v", targetReleases)
	}
	publishedV2, err := repo.PublishSpaceDraft(ctx, owner, target.ID, followedV2.Revision)
	must(t, err)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "仍固定在旧版目标配置", SpaceID: target.ID, SpaceReleaseRevision: publishedV2.Revision,
	})
	must(t, err)
	v3 := publishSpaceSyncVersion(t, repo, owner, source.ID, v2, func(current *store.SpaceConfiguration) {
		current.Types[0].Name = "联动第三版交付"
	})
	runSpaceTemplateSync(t, repo, true)
	checkSpaceTemplateSyncLink(t, repo, owner, target.ID, "current", 3, 3)
	followedV3, err := repo.SpaceDraft(ctx, owner, target.ID)
	must(t, err)
	targetReleases, err = repo.SpaceReleases(ctx, owner, target.ID)
	must(t, err)
	workspace, err := repo.Workspace(ctx, owner, project.ID)
	must(t, err)
	if followedV3.Revision != followedV2.Revision+1 || followedV3.Types[0].Name != "联动第三版交付" ||
		len(targetReleases) != 3 || targetReleases[0].DraftRevision != followedV3.Revision ||
		workspace.SpaceRelease == nil || workspace.SpaceRelease.Revision != publishedV2.Revision {
		t.Fatalf("clean-draft sync failed to publish or silently changed a pinned project: draft=%+v releases=%+v", followedV3, targetReleases)
	}
	v4 := publishSpaceSyncVersion(t, repo, owner, source.ID, v3, func(*store.SpaceConfiguration) {})
	runSpaceTemplateSync(t, repo, true)
	checkSpaceTemplateSyncLink(t, repo, owner, target.ID, "current", 4, 4)
	unchanged, err := repo.SpaceDraft(ctx, owner, target.ID)
	must(t, err)
	if !reflect.DeepEqual(unchanged, followedV3) {
		t.Fatalf("identical synchronized definitions advanced the target draft: %+v", unchanged)
	}
	_, err = repo.SetSpaceMember(ctx, owner, source.ID, viewer.MemberID, "admin")
	must(t, err)
	must(t, repo.RemoveSpaceMember(ctx, owner, target.ID, viewer.MemberID))
	_, err = repo.SpaceTemplateSyncLinks(ctx, viewer, target.ID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	checkSpaceTemplateSyncLink(t, repo, viewer, source.ID, "current", 4, 4)
	setWorkerSpaceRecycled(t, ctx, db, owner, target.ID, true)
	detached, err := repo.DetachSpaceTemplateSyncLink(ctx, viewer, source.ID, link.ID)
	must(t, err)
	if detached.Status != "detached" || detached.DetachedAt == nil {
		t.Fatalf("source-only administrator could not detach from a recycled peer: %+v", detached)
	}
	setWorkerSpaceRecycled(t, ctx, db, owner, target.ID, false)
	_ = publishSpaceSyncVersion(t, repo, owner, source.ID, v4, func(current *store.SpaceConfiguration) {
		current.Types[0].Name = "解绑后来源变更"
	})
	runSpaceTemplateSync(t, repo, false)
	afterDetach, err := repo.SpaceDraft(ctx, owner, target.ID)
	must(t, err)
	if !reflect.DeepEqual(afterDetach, followedV3) {
		t.Fatalf("detached link still changed target or removed definitions: %+v", afterDetach)
	}
	afterDetach.Types[0].Name = "解绑后独立维护交付"
	_, err = repo.SaveSpaceDraft(ctx, owner, target.ID, afterDetach)
	must(t, err)
	verifySpaceTemplateSyncAudit(t, db, owner.TenantID, target.ID, link.ID)
	verifySpaceTemplateSyncClaimHandoff(t, repo, owner)
	t.Run("independent template source", func(t *testing.T) {
		verifyIndependentSpaceTemplateSync(t, db, repo, owner, foreign)
	})
}

func verifyIndependentSpaceTemplateSync(t *testing.T, db *sql.DB, repo *store.Store, actor, foreign store.Principal) {
	t.Helper()
	ctx := t.Context()
	source, err := repo.CreateSpace(ctx, actor, "独立模板同步来源")
	must(t, err)
	target, err := repo.CreateSpace(ctx, actor, "独立模板同步目标")
	must(t, err)
	template, err := repo.CreateTemplate(ctx, actor, store.CreateTemplateInput{
		Name: "独立同步模板", SpaceID: source.ID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	definitions := store.SpaceConfiguration{
		Types: []store.SpaceType{{ID: "delivery", Key: "delivery", Name: "独立交付",
			FieldBindings: []store.SpaceFieldBinding{{FieldID: "summary"}, {FieldID: "old-note"}}}},
		Fields: []store.SpaceField{{ID: "summary", Key: "summary", Name: "原始摘要", Kind: "text"},
			{ID: "old-note", Key: "old-note", Name: "旧依赖", Kind: "text"}},
	}
	draftRevision := int64(1)
	publish := func() store.ProjectTemplateRelease {
		t.Helper()
		saved, err := repo.SaveTemplateDraft(ctx, actor, template.ID, store.SaveProjectTemplateDraftInput{
			DraftRevision: draftRevision, Name: template.Name, SpaceConfiguration: &definitions,
		})
		must(t, err)
		draftRevision = saved.DraftRevision
		release, err := repo.PublishTemplateDraft(ctx, actor, template.ID, draftRevision)
		must(t, err)
		if !release.IndependentDefinitions || release.SpaceReleaseRevision != 0 {
			t.Fatalf("expected an independent template release: %+v", release)
		}
		return release
	}
	v1 := publish()
	input := store.SpaceTemplateImportInput{
		SourceTemplateID: template.ID, SourceTemplateRevision: v1.Revision, ExpectedDraftRevision: 1, FollowSource: true,
		Selections: []store.SpaceDefinitionRef{{Kind: "type", ID: "delivery"}},
		Renames: []store.SpaceTemplateImportRename{{SpaceDefinitionRef: store.SpaceDefinitionRef{Kind: "field", ID: "summary"},
			TargetKey: "local-summary", TargetName: "目标摘要"}},
	}
	_, err = repo.PreviewSpaceTemplateImport(ctx, foreign, target.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	plan, err := repo.PreviewSpaceTemplateImport(ctx, actor, target.ID, input)
	must(t, err)
	if !plan.CanImport || !plan.FollowSource || !plan.SourceIndependentDefinitions || plan.SourceSpaceReleaseRevision != 0 || len(plan.Items) != 3 {
		t.Fatalf("bad independent import preview: %+v", plan)
	}
	imported, err := repo.ImportSpaceTemplate(ctx, actor, target.ID, input, plan.PreviewHash)
	must(t, err)
	link := checkSpaceTemplateSyncLink(t, repo, actor, source.ID, "current", 1, 1)
	if !link.SourceIndependentDefinitions || link.TargetSpaceID != target.ID {
		t.Fatalf("sync list lost independent source provenance: %+v", link)
	}
	_, err = repo.PublishSpaceDraft(ctx, actor, target.ID, imported.Revision)
	must(t, err)

	// Legacy release FKs skip nulls. The independent link must still be bound to its source space.
	unrelated, err := repo.CreateSpace(ctx, actor, "错误独立模板同步来源")
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE space_template_sync_links SET source_space_id=$3 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, link.ID, unrelated.ID)
	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) || postgresError.Code != "23503" {
		t.Fatalf("independent link accepted a source from another space: %v", err)
	}

	definitions.Types[0].Name = "新版独立交付"
	definitions.Types[0].FieldBindings[1].FieldID = "new-note"
	definitions.Fields[0].Name = "来源已改名"
	definitions.Fields[1] = store.SpaceField{ID: "new-note", Key: "new-note", Name: "新依赖", Kind: "number"}
	_ = publish()
	checkSpaceTemplateSyncLink(t, repo, actor, target.ID, "pending", 1, 2)
	for _, spaceID := range []string{source.ID, target.ID} {
		setWorkerSpaceRecycled(t, ctx, db, actor, spaceID, true)
		worked, err := repo.RunNextSpaceTemplateSync(ctx)
		must(t, err)
		if worked {
			t.Fatalf("template sync processed an update through recycled space %q", spaceID)
		}
		setWorkerSpaceRecycled(t, ctx, db, actor, spaceID, false)
		checkSpaceTemplateSyncLink(t, repo, actor, target.ID, "pending", 1, 2)
	}
	type runResult struct {
		worked bool
		err    error
	}
	results := make(chan runResult, 2)
	for range 2 {
		go func() {
			worked, err := repo.RunNextSpaceTemplateSync(ctx)
			results <- runResult{worked: worked, err: err}
		}()
	}
	first, second := <-results, <-results
	must(t, first.err)
	must(t, second.err)
	if first.worked == second.worked {
		t.Fatalf("expected exactly one worker to apply the revision: %t, %t", first.worked, second.worked)
	}
	checkSpaceTemplateSyncLink(t, repo, actor, target.ID, "current", 2, 2)
	updated, err := repo.SpaceDraft(ctx, actor, target.ID)
	must(t, err)
	sourceReleases, err := repo.SpaceReleases(ctx, actor, source.ID)
	must(t, err)
	targetReleases, err := repo.SpaceReleases(ctx, actor, target.ID)
	must(t, err)
	if len(sourceReleases) != 0 || len(targetReleases) != 2 || targetReleases[0].DraftRevision != updated.Revision ||
		updated.Revision != imported.Revision+1 || updated.Types[0].Name != "新版独立交付" || len(updated.Fields) != 2 ||
		!slices.ContainsFunc(updated.Fields, func(f store.SpaceField) bool { return f.Key == "local-summary" && f.Name == "目标摘要" }) ||
		!slices.ContainsFunc(updated.Fields, func(f store.SpaceField) bool { return f.ID == "new-note" && f.Kind == "number" }) {
		t.Fatalf("independent sync lost the pinned rename, dependency closure or release behavior: %+v", updated)
	}
	var provenance bool
	must(t, db.QueryRowContext(ctx, `SELECT initial_template_revision = 1 AND applied_template_revision = 2
		AND initial_space_release_revision IS NULL AND applied_space_release_revision IS NULL
		FROM space_template_sync_links WHERE tenant_id=$1 AND id=$2`, actor.TenantID, link.ID).Scan(&provenance))
	if !provenance {
		t.Fatal("independent link recorded an incorrect release origin")
	}
	var events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_config_audit_events
		WHERE tenant_id=$1 AND space_id=$2 AND event_type IN ('space.template_sync_linked','space.template_sync_applied')
		AND details @> jsonb_build_object('linkId',$3::text,'sourceIndependentDefinitions',true)
		AND NOT (details ? 'sourceSpaceReleaseRevision')`, actor.TenantID, target.ID, link.ID).Scan(&events))
	if events != 2 {
		t.Fatalf("expected two events with independent source provenance, got %d", events)
	}
	_, err = repo.DetachSpaceTemplateSyncLink(ctx, actor, source.ID, link.ID)
	must(t, err)
	definitions.Types[0].Name = "解绑后的来源更新"
	_ = publish()
	runSpaceTemplateSync(t, repo, false)
	checkSpaceTemplateSyncLink(t, repo, actor, target.ID, "detached", 2, 3)
	updated.Types[0].Name = "解除同步后恢复本地编辑"
	_, err = repo.SaveSpaceDraft(ctx, actor, target.ID, updated)
	must(t, err)
}

func verifyLinkedRenameDigest(t *testing.T, repo *store.Store, actor store.Principal, source store.ProjectTemplateRelease) {
	t.Helper()
	ctx := t.Context()
	target, err := repo.CreateSpace(ctx, actor, "确认持续联动重命名")
	must(t, err)
	ref := store.SpaceDefinitionRef{Kind: "field", ID: "summary"}
	input := store.SpaceTemplateImportInput{
		SourceTemplateID: source.ID, SourceTemplateRevision: source.Revision, ExpectedDraftRevision: 1,
		Selections: []store.SpaceDefinitionRef{ref},
		Renames:    []store.SpaceTemplateImportRename{{SpaceDefinitionRef: ref, TargetKey: "summary", TargetName: "交付摘要"}},
	}
	importPlan, err := repo.PreviewSpaceTemplateImport(ctx, actor, target.ID, input)
	must(t, err)
	previous, err := repo.ImportSpaceTemplate(ctx, actor, target.ID, input, importPlan.PreviewHash)
	must(t, err)
	input.ExpectedDraftRevision, input.FollowSource = previous.Revision, true
	pinned, err := repo.PreviewSpaceTemplateImport(ctx, actor, target.ID, input)
	must(t, err)
	follows := input
	follows.Renames = nil
	following, err := repo.PreviewSpaceTemplateImport(ctx, actor, target.ID, follows)
	must(t, err)
	if !pinned.CanImport || !following.CanImport || !reflect.DeepEqual(pinned.Items, following.Items) ||
		pinned.PreviewHash == following.PreviewHash {
		t.Fatalf("equal current mappings failed to distinguish future rename behavior: pinned=%+v follows=%+v", pinned, following)
	}
	_, err = repo.ImportSpaceTemplate(ctx, actor, target.ID, input, following.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_space_template_import_preview")
}

func verifySpaceTemplateSyncClaimHandoff(t *testing.T, repo *store.Store, owner store.Principal) {
	t.Helper()
	ctx := t.Context()
	target, err := repo.CreateSpace(ctx, owner, "等待所有权释放的目标")
	must(t, err)
	start := func(name string, definitions store.SpaceConfiguration, selection store.SpaceDefinitionRef) (store.Space, store.ProjectTemplateRelease) {
		t.Helper()
		source, err := repo.CreateSpace(ctx, owner, name)
		must(t, err)
		release := publishAccessPolicyRelease(t, repo, owner, source.ID, definitions)
		template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
			Name: name, SpaceID: source.ID, SpaceReleaseRevision: release.Revision, DraftOnly: true,
		})
		must(t, err)
		version, err := repo.PublishTemplateDraft(ctx, owner, template.ID, 1)
		must(t, err)
		targetDraft, err := repo.SpaceDraft(ctx, owner, target.ID)
		must(t, err)
		input := store.SpaceTemplateImportInput{
			SourceTemplateID: template.ID, SourceTemplateRevision: version.Revision, ExpectedDraftRevision: targetDraft.Revision,
			Selections: []store.SpaceDefinitionRef{selection}, FollowSource: true,
		}
		plan, err := repo.PreviewSpaceTemplateImport(ctx, owner, target.ID, input)
		must(t, err)
		if !plan.CanImport {
			t.Fatalf("could not create fixture link: %+v", plan)
		}
		_, err = repo.ImportSpaceTemplate(ctx, owner, target.ID, input, plan.PreviewHash)
		must(t, err)
		return source, version
	}
	field := store.SpaceField{ID: "transferred", Key: "transferred", Name: "可接管的共享定义", Kind: "text"}
	fieldSource, _ := start("原始字段来源", store.SpaceConfiguration{Revision: 1, Fields: []store.SpaceField{field}},
		store.SpaceDefinitionRef{Kind: "field", ID: field.ID})
	typeSource, typeV1 := start("新依赖来源", store.SpaceConfiguration{Revision: 1,
		Types: []store.SpaceType{{ID: "request", Key: "request", Name: "服务请求"}}},
		store.SpaceDefinitionRef{Kind: "type", ID: "request"})
	fieldLink := checkSpaceTemplateSyncLink(t, repo, owner, fieldSource.ID, "current", 1, 1)
	_ = publishSpaceSyncVersion(t, repo, owner, typeSource.ID, typeV1, func(current *store.SpaceConfiguration) {
		current.Fields = append(current.Fields, field)
		current.Types[0].FieldBindings = append(current.Types[0].FieldBindings, store.SpaceFieldBinding{FieldID: field.ID})
	})
	runSpaceTemplateSync(t, repo, true)
	checkSpaceTemplateSyncLink(t, repo, owner, typeSource.ID, "blocked", 1, 2)
	beforeDetach, err := repo.SpaceDraft(ctx, owner, target.ID)
	must(t, err)
	_, err = repo.DetachSpaceTemplateSyncLink(ctx, owner, fieldSource.ID, fieldLink.ID)
	must(t, err)
	afterDetach, err := repo.SpaceDraft(ctx, owner, target.ID)
	must(t, err)
	if !reflect.DeepEqual(beforeDetach, afterDetach) {
		t.Fatalf("detachment changed draft while releasing ownership: %+v", afterDetach)
	}
	checkSpaceTemplateSyncLink(t, repo, owner, typeSource.ID, "pending", 1, 2)
	runSpaceTemplateSync(t, repo, true)
	checkSpaceTemplateSyncLink(t, repo, owner, typeSource.ID, "current", 2, 2)
	afterRetry, err := repo.SpaceDraft(ctx, owner, target.ID)
	must(t, err)
	if len(afterRetry.Fields) != 1 || !reflect.DeepEqual(afterRetry.Fields[0], field) || len(afterRetry.Types) != 1 ||
		len(afterRetry.Types[0].FieldBindings) != 1 || afterRetry.Types[0].FieldBindings[0].FieldID != field.ID {
		t.Fatalf("retried link failed to reuse released equivalent field: %+v", afterRetry)
	}
	afterRetry.Fields[0].Name = "尝试编辑重新接管的字段"
	_, err = repo.SaveSpaceDraft(ctx, owner, target.ID, afterRetry)
	requireDomainError(t, err, http.StatusConflict, "space_template_sync_definition_locked")
}

func publishSpaceSyncVersion(t *testing.T, repo *store.Store, actor store.Principal, spaceID string, previous store.ProjectTemplateRelease, change func(*store.SpaceConfiguration)) store.ProjectTemplateRelease {
	t.Helper()
	ctx := t.Context()
	draft, err := repo.SpaceDraft(ctx, actor, spaceID)
	must(t, err)
	change(&draft)
	release := publishAccessPolicyRelease(t, repo, actor, spaceID, draft)
	templateDraft, err := repo.SaveTemplateDraft(ctx, actor, previous.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: previous.DraftRevision, Name: previous.Name, SpaceReleaseRevision: &release.Revision,
	})
	must(t, err)
	next, err := repo.PublishTemplateDraft(ctx, actor, previous.ID, templateDraft.DraftRevision)
	must(t, err)
	return next
}

func checkSpaceTemplateSyncLink(t *testing.T, repo *store.Store, actor store.Principal, spaceID, status string, applied, latest int64) store.SpaceTemplateSyncLink {
	t.Helper()
	links, err := repo.SpaceTemplateSyncLinks(t.Context(), actor, spaceID)
	must(t, err)
	if len(links) != 1 || links[0].Status != status || links[0].AppliedTemplateRevision != applied || links[0].LatestTemplateRevision != latest {
		t.Fatalf("want link %s applied %d latest %d: %+v", status, applied, latest, links)
	}
	return links[0]
}

func runSpaceTemplateSync(t *testing.T, repo *store.Store, wantWork bool) {
	t.Helper()
	worked, err := repo.RunNextSpaceTemplateSync(t.Context())
	must(t, err)
	if worked != wantWork {
		t.Fatalf("sync worker performed work = %t, want %t", worked, wantWork)
	}
}

func verifySpaceTemplateSyncAudit(t *testing.T, db *sql.DB, tenantID, spaceID, linkID string) {
	t.Helper()
	ctx := t.Context()
	var blocked, applied, published, detached int
	must(t, db.QueryRowContext(ctx, `SELECT
		COUNT(*) FILTER (WHERE event_type = 'space.template_sync_blocked' AND actor_space_template_sync_link_id = $3 AND actor_member_id IS NULL),
		COUNT(*) FILTER (WHERE event_type = 'space.template_sync_applied' AND actor_space_template_sync_link_id = $3 AND actor_member_id IS NULL),
		COUNT(*) FILTER (WHERE event_type = 'space.config_published' AND actor_space_template_sync_link_id = $3 AND actor_member_id IS NULL),
		COUNT(*) FILTER (WHERE event_type = 'space.template_sync_detached' AND actor_space_template_sync_link_id IS NULL AND actor_member_id IS NOT NULL)
		FROM space_config_audit_events WHERE tenant_id = $1 AND space_id = $2`, tenantID, spaceID, linkID).
		Scan(&blocked, &applied, &published, &detached))
	if blocked != 1 || applied != 3 || published != 1 || detached != 1 {
		t.Fatalf("bad audit event identity or duplication: blocked=%d applied=%d published=%d detached=%d", blocked, applied, published, detached)
	}
}
