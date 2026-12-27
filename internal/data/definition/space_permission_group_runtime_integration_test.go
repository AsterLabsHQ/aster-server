package definition_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func TestSpacePermissionGroupRuntimeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	makeProject := func(name string) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), name)
		must(t, err)
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, member.MemberID, "member")
		must(t, err)
		release := publishDefinitionTemplate(t, repo, admin, space.ID, configmodel.ProjectDefinition{
			Revision: 1,
			Types: []configmodel.ProjectWorkItemType{
				{ID: "restricted", Key: "restricted", Name: "按类型限制"},
				{ID: "conditional", Key: "conditional", Name: "按条件限制"},
				{ID: "action", Key: "action", Name: "按动作限制", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "private"}}},
			},
			Fields: []configmodel.ProjectField{{ID: "private", Key: "private", Name: "内部说明", Kind: "text"}},
		})
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
		return project
	}
	inside := makeProject("组所属空间")
	outside := makeProject("另一个空间")
	const groupID = "local-runtime-group"
	_, err := db.ExecContext(ctx, `INSERT INTO tenant_permission_groups (tenant_id, space_id, id, name) VALUES ($1,$2,$3,$4)`,
		admin.TenantID, inside.SpaceID, groupID, "空间级执行组")
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO tenant_permission_group_members (tenant_id, group_id, member_id) VALUES ($1,$2,$3)`,
		admin.TenantID, groupID, member.MemberID)
	must(t, err)

	installPolicies := func(project definitionmodel.Project) {
		t.Helper()
		// Deliberately persist the same group reference in both projects. Current
		// publication rejects the foreign reference. Runtime must still fail closed.
		_, err := db.ExecContext(ctx, `UPDATE entity_types SET read_group_ids = ARRAY[$3::text]
			WHERE (tenant_id, project_id, id) = ($1,$2,'restricted')`, admin.TenantID, project.ID, groupID)
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE entity_types SET visibility_rules = jsonb_build_array(
			jsonb_build_object('match','always','groupIds',jsonb_build_array($3::text)))
			WHERE (tenant_id, project_id, id) = ($1,$2,'conditional')`, admin.TenantID, project.ID, groupID)
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE entity_types SET action_policy = jsonb_build_object(
			'create',jsonb_build_object('groupIds',jsonb_build_array($3::text)))
			WHERE (tenant_id, project_id, id) = ($1,$2,'action')`, admin.TenantID, project.ID, groupID)
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_group_ids = ARRAY[$3::text], write_group_ids = ARRAY[$3::text]
			WHERE (tenant_id, project_id, type_id, id) = ($1,$2,'action','private')`, admin.TenantID, project.ID, groupID)
		must(t, err)
	}
	installPolicies(inside)
	installPolicies(outside)
	recordInput := workitemmodel.CreateWorkItemInput{TypeID: "action", Title: "范围判断",
		Values: map[string]json.RawMessage{"private": json.RawMessage(`"空间内可读"`)}}
	checkProject := func(project definitionmodel.Project, allowed bool) {
		t.Helper()
		for _, typeID := range []string{"restricted", "conditional"} {
			row, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: "范围测试"}, "")
			must(t, err)
			points, err := repo.WorkItemQuery.QueryRecords(ctx, workItemQueryCaller(member), project.ID, workitemqueryfixture.RecordQueryInput{})
			must(t, err)
			if found := slices.ContainsFunc(points.Items, func(item workitemqueryfixture.RecordQueryItem) bool { return item.ID == row.ID }); found != allowed {
				t.Fatalf("row listed outside effective scope: project=%s type=%s found=%t allowed=%t", project.Name, typeID, found, allowed)
			}
		}
		row, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, recordInput, "")
		must(t, err)
		visible, err := repo.WorkItems.Record(ctx, workItemActor(member), project.ID, row.ID)
		must(t, err)
		if _, hasPrivate := visible.Values["private"]; hasPrivate != allowed {
			t.Fatalf("unexpected field disclosure for %s: %+v", project.Name, visible.Values)
		}
		_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(member), project.ID, recordInput, "")
		if allowed {
			must(t, err)
		} else {
			requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
		}
	}
	checkProject(inside, true)
	checkProject(outside, false)

	t.Run("a malformed foreign reference does not lock the foreign group", func(t *testing.T) {
		const foreignID = "foreign-runtime-group"
		_, err := db.ExecContext(ctx, `INSERT INTO tenant_permission_groups (tenant_id, space_id, id, name)
			VALUES ($1,$2,$3,$4)`, admin.TenantID, outside.SpaceID, foreignID, "另一个空间的权限组")
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE entity_types SET read_group_ids = ARRAY[$3::text,$4::text]
			WHERE (tenant_id, project_id, id) = ($1,$2,'restricted')`, admin.TenantID, inside.ID, groupID, foreignID)
		must(t, err)
		row, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), inside.ID, workitemmodel.CreateWorkItemInput{TypeID: "restricted", Title: "锁边界"}, "")
		must(t, err)

		tx, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer tx.Rollback()
		var id string
		must(t, tx.QueryRowContext(ctx, `SELECT id FROM tenant_permission_groups
			WHERE (tenant_id, id) = ($1,$2) FOR UPDATE`, admin.TenantID, foreignID).Scan(&id))

		writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		title := "同空间的编辑不等待异空间权限组"
		updated, err := repo.WorkItems.UpdateRecord(writeCtx, workItemActor(member), inside.ID, row.ID, workitemtx.UpdateRecordTxInput{Revision: row.Revision, Title: &title})
		must(t, err)
		if updated.Title != title {
			t.Fatalf("eligible record edit was not applied: %+v", updated)
		}
	})

	// A stale roster on its own must never revive a grant for a former member.
	_, err = db.ExecContext(ctx, `DELETE FROM space_members WHERE (tenant_id, space_id, member_id) = ($1,$2,$3)`,
		admin.TenantID, inside.SpaceID, member.MemberID)
	must(t, err)
	checkProject(inside, false)
}
