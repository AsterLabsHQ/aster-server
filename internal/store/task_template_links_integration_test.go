package store_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestTaskTemplateLinksOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	modeler := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	rigger := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.CreateSpace(ctx, admin, "内容制作工序关联")
	must(t, err)
	template, err := repo.CreateTemplate(ctx, admin, store.CreateTemplateInput{
		Name: "角色制作模板", SpaceID: space.ID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	single := 1
	definitions := store.SpaceConfiguration{Revision: 1,
		Types: []store.SpaceType{
			{ID: "asset", Key: "asset", Name: "资产", RoleIDs: []string{"modeler", "rigger"}},
			{ID: "model", Key: "model", Name: "建模任务", IsTask: true,
				VisibilityRules: []store.WorkItemVisibilityRule{{ID: "model-access", Name: "资产建模角色可见", Match: "always",
					RelatedParticipants: []store.WorkItemRelatedParticipant{{RelationID: "asset_models", Direction: "reverse", RoleIDs: []string{"modeler"}}}}}},
			{ID: "rig", Key: "rig", Name: "绑定任务", IsTask: true,
				VisibilityRules: []store.WorkItemVisibilityRule{{ID: "rig-access", Name: "资产绑定角色或建模任务参与者可见", Match: "always",
					RelatedParticipants: []store.WorkItemRelatedParticipant{{RelationID: "asset_rigs", Direction: "reverse", RoleIDs: []string{"rigger"}},
						{RelationID: "model_rigs", Direction: "reverse"}}}}},
		},
		Roles: []store.SpaceRole{{ID: "modeler", Key: "modeler", Name: "建模负责人"}, {ID: "rigger", Key: "rigger", Name: "绑定负责人"}},
		Relations: []store.Relation{
			{ID: "asset_models", Name: "建模资产工序", ReverseName: "建模所属资产", SourceTypeID: "asset", TargetTypeID: "model"},
			{ID: "asset_rigs", Name: "绑定资产工序", ReverseName: "绑定所属资产", SourceTypeID: "asset", TargetTypeID: "rig", SourceMax: &single},
			{ID: "model_rigs", Name: "下游绑定", ReverseName: "待绑定模型", SourceTypeID: "model", TargetTypeID: "rig"},
		},
	}
	pack := []store.TaskTemplate{{ID: "asset-pack", Name: "角色的建模与绑定工序", ParentTypeID: "asset", DefaultOnCreate: true,
		Items: []store.TaskTemplateItem{
			{ID: "rig-step", Title: "绑定角色", TypeID: "rig", AssigneeRoleID: "rigger", DependsOn: []string{"model-step"},
				InitialLinks: []store.TaskTemplateInitialLink{{RelationID: "asset_rigs", Direction: "reverse"},
					{RelationID: "model_rigs", Direction: "reverse", TargetItemID: "model-step"}}},
			{ID: "model-step", Title: "建模角色", TypeID: "model", AssigneeRoleID: "modeler",
				InitialLinks: []store.TaskTemplateInitialLink{{RelationID: "asset_models", Direction: "reverse"}}},
		}},
	}
	draft, err := repo.SaveTemplateDraft(ctx, admin, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, SpaceConfiguration: &definitions, TaskTemplates: &pack,
	})
	must(t, err)
	release, err := repo.PublishTemplateDraft(ctx, admin, template.ID, draft.DraftRevision)
	must(t, err)
	pack[0].Items[1].Title = "新版建模工序"
	newDraft, err := repo.SaveTemplateDraft(ctx, admin, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: template.Name, TaskTemplates: &pack,
	})
	must(t, err)
	_, err = repo.PublishTemplateDraft(ctx, admin, template.ID, newDraft.DraftRevision)
	must(t, err)
	copyResult, err := repo.CopyTemplateToSpace(ctx, admin, template.ID, release.Revision, store.TemplateSpaceCopyInput{Name: "复用工序关联空间"}, "task-link-copy")
	must(t, err)
	copyRelease, err := repo.TemplateRelease(ctx, admin, copyResult.Template.ID, copyResult.Template.Revision)
	must(t, err)
	if !slices.Contains(copyRelease.Configuration.TaskTemplates[0].Items[0].InitialLinks, store.TaskTemplateInitialLink{
		RelationID: "model_rigs", Direction: "reverse", TargetItemID: "model-step",
	}) {
		t.Fatal("copying the project template lost the forward sibling reference")
	}
	project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{
		Name: "有工序关联的资产项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision,
	})
	must(t, err)
	for _, actor := range []store.Principal{modeler, rigger} {
		_, err := repo.SetProjectMember(ctx, admin, project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	roleAssignments := map[string][]string{"modeler": {modeler.MemberID}, "rigger": {rigger.MemberID}}
	makeAsset := func(title string, skip bool) store.Record {
		t.Helper()
		input := store.CreateRecordInput{TypeID: "asset", Title: title, RoleAssignments: roleAssignments}
		if skip {
			input.TaskTemplate = &store.CreateRecordTaskTemplateInput{Skip: true}
		}
		item, err := repo.CreateRecord(ctx, admin, project.ID, input, "")
		must(t, err)
		return item
	}
	parent := makeAsset("阿岚", true)
	position := func() int64 {
		t.Helper()
		var value int64
		must(t, db.QueryRowContext(ctx, `SELECT COALESCE(max(position),0) FROM event_outbox WHERE project_id=$1`, project.ID).Scan(&value))
		return value
	}
	beforeApply := position()
	apply, err := repo.ApplyTaskTemplate(ctx, modeler, project.ID, parent.ID, "asset-pack", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(apply.Items) != 2 {
		t.Fatalf("expected two generated tasks: %+v", apply.Items)
	}
	rig, model := apply.Items[0], apply.Items[1]
	if rig.TypeID != "rig" || model.TypeID != "model" || model.Title != "建模角色" || rig.OwnerID != parent.ID || model.OwnerID != parent.ID ||
		!slices.Equal(model.AssigneeIDs, []string{modeler.MemberID}) || !slices.Equal(rig.AssigneeIDs, []string{rigger.MemberID}) ||
		!slices.Equal(rig.PredecessorIDs, []string{model.ID}) {
		t.Fatalf("unexpected generated task ownership, roles, dependencies, or order: %+v", apply.Items)
	}
	var workItems, links, publicChildren int
	var lastCreate, firstLink, applyPosition int64
	must(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE event_type='work_item.created'), count(*) FILTER (WHERE event_type='work_item.linked'),
		count(*) FILTER (WHERE event_type IN ('work_item.created','work_item.linked') AND customer_visible),
		max(position) FILTER (WHERE event_type='work_item.created'), min(position) FILTER (WHERE event_type='work_item.linked'),
		max(position) FILTER (WHERE event_type='task_template.applied')
		FROM event_outbox WHERE project_id=$1 AND position>$2`, project.ID, beforeApply).
		Scan(&workItems, &links, &publicChildren, &lastCreate, &firstLink, &applyPosition))
	if workItems != 2 || links != 3 || publicChildren != 0 || !(lastCreate < firstLink && firstLink < applyPosition) {
		t.Fatalf("incorrect batch event counts or positions: created=%d linked=%d public=%d %d/%d/%d", workItems, links, publicChildren, lastCreate, firstLink, applyPosition)
	}
	beforeReplay := position()
	replay, err := repo.ApplyTaskTemplate(ctx, modeler, project.ID, parent.ID, "asset-pack", store.ApplyTaskTemplateInput{})
	must(t, err)
	if replay.Items[0].ID != rig.ID || replay.Items[1].ID != model.ID || position() != beforeReplay {
		t.Fatal("idempotent retry added rows or events")
	}
	_, err = repo.Record(ctx, rigger, project.ID, rig.ID)
	must(t, err)
	_, err = repo.Record(ctx, rigger, project.ID, model.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	allowedLinks, err := repo.ListRecordLinks(ctx, modeler, project.ID, rig.ID, store.RecordLinkQueryInput{})
	must(t, err)
	if len(allowedLinks.Items) != 2 {
		t.Fatalf("the generating member cannot see both allowed links: %+v", allowedLinks.Items)
	}
	_, err = repo.UpdateRecord(ctx, admin, project.ID, parent.ID, store.UpdateRecordInput{
		Revision: parent.Revision, RoleAssignments: map[string][]string{"rigger": {rigger.MemberID}},
	})
	must(t, err)
	for _, child := range apply.Items {
		_, err = repo.Record(ctx, modeler, project.ID, child.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	}
	_, err = repo.ApplyTaskTemplate(ctx, modeler, project.ID, parent.ID, "asset-pack", store.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	defaultParent := makeAsset("自动生成工序的阿禾", false)
	if defaultParent.TaskTemplateApplication == nil || len(defaultParent.TaskTemplateApplication.TaskIDs) != 2 {
		t.Fatalf("default creation did not apply published template: %+v", defaultParent)
	}
	blockedParent := makeAsset("上限冲突", true)
	_, err = repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "rig", Title: "占用唯一绑定槽位",
		InitialLinks: []store.CreateRecordInitialLink{{RelationID: "asset_rigs", Direction: "reverse", RecordID: blockedParent.ID}}}, "")
	must(t, err)
	beforeRollback := position()
	_, err = repo.ApplyTaskTemplate(ctx, modeler, project.ID, blockedParent.ID, "asset-pack", store.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	var tasks, receipts int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM tasks WHERE project_id=$1 AND owner_id=$2),
		(SELECT count(*) FROM task_template_applications WHERE project_id=$1 AND parent_id=$2)`, project.ID, blockedParent.ID).Scan(&tasks, &receipts))
	if tasks != 0 || receipts != 0 || position() != beforeRollback {
		t.Fatal("failed task template left staged tasks, receipts, or events")
	}
	deniedParent := makeAsset("只拥有绑定资格", true)
	beforeDenial := position()
	_, err = repo.ApplyTaskTemplate(ctx, rigger, project.ID, deniedParent.ID, "asset-pack", store.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusForbidden, "record_visibility_rule_forbidden")
	var remainingLinks int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM tasks WHERE project_id=$1 AND owner_id=$2),
		(SELECT count(*) FROM record_links WHERE project_id=$1 AND source_id=$2),
		(SELECT count(*) FROM task_template_applications WHERE project_id=$1 AND parent_id=$2)`, project.ID, deniedParent.ID).
		Scan(&tasks, &remainingLinks, &receipts))
	if tasks != 0 || remainingLinks != 0 || receipts != 0 || position() != beforeDenial {
		t.Fatal("audience denial after writing links did not roll back the whole batch")
	}
}
