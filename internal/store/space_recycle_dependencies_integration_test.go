package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestSpaceRecycleDependenciesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	definition := sampleSpaceConfiguration()
	definition.Revision = 1
	definition.Types = append(definition.Types, store.SpaceType{ID: "date-task", Key: "date-task", Name: "排期任务", IsTask: true})
	createSpace := func(name string) (store.Space, store.SpaceRelease) {
		t.Helper()
		space, err := repo.CreateSpace(ctx, owner, name)
		must(t, err)
		return space, publishAccessPolicyRelease(t, repo, owner, space.ID, definition)
	}
	type endpoint struct {
		projectID string
		rootID    string
		taskID    string
	}
	createEndpoint := func(space store.Space, release store.SpaceRelease, name string) endpoint {
		t.Helper()
		project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
			Name: name, SpaceID: space.ID, SpaceReleaseRevision: release.Revision,
		})
		must(t, err)
		root, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{TypeID: "bug", Title: name}, "")
		must(t, err)
		task, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{TypeID: "date-task", Title: name + "排期", OwnerID: root.ID}, "")
		must(t, err)
		return endpoint{projectID: project.ID, rootID: root.ID, taskID: task.ID}
	}
	sourceSpace, sourceRelease := createSpace("回收空间")
	peerSpace, peerRelease := createSpace("外部空间")
	source := createEndpoint(sourceSpace, sourceRelease, "回收空间起点")
	internal := createEndpoint(sourceSpace, sourceRelease, "回收空间终点")
	peer := createEndpoint(peerSpace, peerRelease, "外部空间终点")
	deleteSpace := func(space store.Space) (store.SpaceRecycleBinEntry, error) {
		return repo.DeleteSpace(ctx, owner, space.ID, store.DeleteSpaceInput{Revision: 1, ConfirmName: space.Name})
	}
	requireBlocked := func(space store.Space, code string) {
		t.Helper()
		_, err := deleteSpace(space)
		requireDomainError(t, err, http.StatusConflict, code)
	}
	insertPlanDependency := func(target, predecessor endpoint) string {
		t.Helper()
		var id string
		must(t, db.QueryRowContext(ctx, `INSERT INTO cross_project_plan_dependencies
			(tenant_id,id,target_project_id,target_root_record_id,target_record_id,
			 predecessor_project_id,predecessor_root_record_id,predecessor_record_id,kind)
			VALUES ($1,gen_random_uuid(),$2,$3,$4,$5,$6,$7,'finish_to_finish') RETURNING id`,
			owner.TenantID, target.projectID, target.rootID, target.taskID, predecessor.projectID, predecessor.rootID, predecessor.taskID).Scan(&id))
		return id
	}
	insertDateRule := func(target, predecessor endpoint) string {
		t.Helper()
		var id string
		must(t, db.QueryRowContext(ctx, `INSERT INTO cross_project_plan_date_rules
			(tenant_id,id,target_project_id,target_root_record_id,target_record_id,
			 source_project_id,source_root_record_id,source_record_id,source_date,target_date,offset_workdays)
			VALUES ($1,gen_random_uuid(),$2,$3,$4,$5,$6,$7,'start','start',0) RETURNING id`,
			owner.TenantID, target.projectID, target.rootID, target.taskID, predecessor.projectID, predecessor.rootID, predecessor.taskID).Scan(&id))
		return id
	}
	insertBinding := func(project, bound endpoint) {
		t.Helper()
		_, err := db.ExecContext(ctx, `INSERT INTO project_cross_project_date_rule_bindings (tenant_id,project_id,revision,bindings)
			VALUES ($1,$2,1,jsonb_build_array(jsonb_build_object('projectId',$3::text)))`, owner.TenantID, project.projectID, bound.projectID)
		must(t, err)
	}
	internalDependencyID := insertPlanDependency(source, internal)
	externalDependencyID := insertPlanDependency(source, peer)
	requireBlocked(sourceSpace, "space_has_cross_project_plan_dependencies")
	requireBlocked(peerSpace, "space_has_cross_project_plan_dependencies")
	_, err := db.ExecContext(ctx, `DELETE FROM cross_project_plan_dependencies WHERE (tenant_id,id)=($1,$2)`, owner.TenantID, externalDependencyID)
	must(t, err)

	internalRuleID := insertDateRule(source, internal)
	externalRuleID := insertDateRule(peer, source)
	requireBlocked(sourceSpace, "space_has_cross_project_date_rules")
	requireBlocked(peerSpace, "space_has_cross_project_date_rules")
	_, err = db.ExecContext(ctx, `DELETE FROM cross_project_plan_date_rules WHERE (tenant_id,id)=($1,$2)`, owner.TenantID, externalRuleID)
	must(t, err)

	insertBinding(source, internal)
	insertBinding(peer, source)
	requireBlocked(sourceSpace, "space_has_cross_project_date_rule_bindings")
	requireBlocked(peerSpace, "space_has_cross_project_date_rule_bindings")
	_, err = db.ExecContext(ctx, `DELETE FROM project_cross_project_date_rule_bindings WHERE (tenant_id,project_id)=($1,$2)`, owner.TenantID, peer.projectID)
	must(t, err)

	relation, err := repo.CreateCrossSpaceRelation(ctx, owner, sourceSpace.ID, store.CreateCrossSpaceRelationInput{
		Name: "关联缺陷", ReverseName: "被关联缺陷",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: sourceSpace.ID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: peerSpace.ID, TypeID: "bug"},
	})
	must(t, err)
	requireBlocked(sourceSpace, "space_has_cross_space_relations")
	requireBlocked(peerSpace, "space_has_cross_space_relations")
	active, err := repo.AcceptCrossSpaceRelation(ctx, owner, peerSpace.ID, relation.ID, relation.Revision)
	must(t, err)
	edge, err := repo.CreateCrossSpaceRecordLink(ctx, owner, source.projectID, source.rootID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: active.ID, TargetProjectID: peer.projectID, TargetRecordID: peer.rootID,
	})
	must(t, err)
	requireBlocked(sourceSpace, "space_has_cross_space_relations")
	_, err = repo.RevokeCrossSpaceRelation(ctx, owner, sourceSpace.ID, active.ID, active.Revision)
	must(t, err)

	tpl, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "同步模板", SpaceID: sourceSpace.ID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	draft, err := repo.SaveTemplateDraft(ctx, owner, tpl.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: tpl.Name, SpaceConfiguration: &definition,
	})
	must(t, err)
	published, err := repo.PublishTemplateDraft(ctx, owner, tpl.ID, draft.DraftRevision)
	must(t, err)
	receiver, err := repo.CreateSpace(ctx, owner, "模板同步接收空间")
	must(t, err)
	receiverDraft, err := repo.SpaceDraft(ctx, owner, receiver.ID)
	must(t, err)
	input := store.SpaceTemplateImportInput{SourceTemplateID: tpl.ID, SourceTemplateRevision: published.Revision,
		ExpectedDraftRevision: receiverDraft.Revision, Selections: []store.SpaceDefinitionRef{{Kind: "type", ID: "bug"}}, FollowSource: true}
	preview, err := repo.PreviewSpaceTemplateImport(ctx, owner, receiver.ID, input)
	must(t, err)
	_, err = repo.ImportSpaceTemplate(ctx, owner, receiver.ID, input, preview.PreviewHash)
	must(t, err)
	requireBlocked(sourceSpace, "space_has_template_sync_links")
	requireBlocked(receiver, "space_has_template_sync_links")
	links, err := repo.SpaceTemplateSyncLinks(ctx, owner, receiver.ID)
	must(t, err)
	if len(links) != 1 {
		t.Fatalf("expected one template sync link, got %+v", links)
	}
	_, err = repo.DetachSpaceTemplateSyncLink(ctx, owner, receiver.ID, links[0].ID)
	must(t, err)

	deleted, err := deleteSpace(sourceSpace)
	must(t, err)
	if deleted.DeletedAt == nil || deleted.Revision != 2 {
		t.Fatalf("expected the space to be recycled after all external dependencies were retired, got %+v", deleted)
	}
	var preserved bool
	must(t, db.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM cross_project_plan_dependencies WHERE (tenant_id,id)=($1,$2))
		AND EXISTS (SELECT 1 FROM cross_project_plan_date_rules WHERE (tenant_id,id)=($1,$3))
		AND EXISTS (SELECT 1 FROM project_cross_project_date_rule_bindings WHERE (tenant_id,project_id)=($1,$4))
		AND EXISTS (SELECT 1 FROM cross_space_record_links WHERE (tenant_id,id)=($1,$5))
		AND EXISTS (SELECT 1 FROM cross_space_relations WHERE (tenant_id,id)=($1,$6) AND state='revoked')
		AND EXISTS (SELECT 1 FROM space_template_sync_links WHERE (tenant_id,id)=($1,$7) AND detached_at IS NOT NULL)`,
		owner.TenantID, internalDependencyID, internalRuleID, source.projectID, edge.ID, relation.ID, links[0].ID).Scan(&preserved))
	if !preserved {
		t.Fatal("space recycle removed an intra-space dependency or historical relationship")
	}
}
