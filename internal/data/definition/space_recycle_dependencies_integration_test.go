package definition_test

import (
	"net/http"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSpaceRecycleDependenciesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	crossSpace := repo.CrossSpace
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	definition := projectfixture.SampleDefinition()
	definition.Revision = 1
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: "date-task", Key: "date-task", Name: "排期任务", IsTask: true})
	createSpace := func(name string) (definitionmodel.Space, configmodel.ProjectTemplateRelease) {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), name)
		must(t, err)
		return space, publishDefinitionTemplate(t, repo, owner, space.ID, definition)
	}
	type endpoint struct {
		projectID string
		rootID    string
		taskID    string
	}
	createEndpoint := func(space definitionmodel.Space, release configmodel.ProjectTemplateRelease, name string) endpoint {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: name}, "")
		must(t, err)
		task, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "date-task", Title: name + "排期", OwnerID: root.ID}, "")
		must(t, err)
		return endpoint{projectID: project.ID, rootID: root.ID, taskID: task.ID}
	}
	sourceSpace, sourceRelease := createSpace("回收空间")
	peerSpace, peerRelease := createSpace("外部空间")
	source := createEndpoint(sourceSpace, sourceRelease, "回收空间起点")
	internal := createEndpoint(sourceSpace, sourceRelease, "回收空间终点")
	peer := createEndpoint(peerSpace, peerRelease, "外部空间终点")
	deleteSpace := func(space definitionmodel.Space) (definitionfixture.SpaceRecycleBinEntry, error) {
		return repo.Definition.DeleteSpace(ctx, definitionActorForTest(owner), space.ID, definitionfixture.DeleteSpaceInput{Revision: 1, ConfirmName: space.Name})
	}
	requireBlocked := func(space definitionmodel.Space, code string) {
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

	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(owner), sourceSpace.ID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "关联缺陷", ReverseName: "被关联缺陷",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: sourceSpace.ID, ProjectID: source.projectID, TypeID: "bug"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: peerSpace.ID, ProjectID: peer.projectID, TypeID: "bug"},
	})
	must(t, err)
	requireBlocked(sourceSpace, "space_has_cross_space_relations")
	requireBlocked(peerSpace, "space_has_cross_space_relations")
	active, err := crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), peerSpace.ID, relation.ID, relation.Revision)
	must(t, err)
	edge, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.projectID, source.rootID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: active.ID, TargetProjectID: peer.projectID, TargetRecordID: peer.rootID,
	})
	must(t, err)
	requireBlocked(sourceSpace, "space_has_cross_space_relations")
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(owner), sourceSpace.ID, active.ID, active.Revision)
	must(t, err)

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
		AND EXISTS (SELECT 1 FROM cross_space_relations WHERE (tenant_id,id)=($1,$6) AND state='revoked')`,
		owner.TenantID, internalDependencyID, internalRuleID, source.projectID, edge.ID, relation.ID).Scan(&preserved))
	if !preserved {
		t.Fatal("space recycle removed an intra-space dependency or historical relationship")
	}
}
