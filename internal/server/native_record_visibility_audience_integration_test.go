package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRelatedRecordVisibilityPathsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "末端来源可见组", MemberIDs: []string{viewer.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "关联权限链路")
	must(t, err)
	config := configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{
				ID: "note", Key: "note", Name: "条目",
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "inherits"}},
				VisibilityRules: []configmodel.WorkItemVisibilityRule{{
					ID: "use-parent", Name: "跟随父项或来源", Match: "all",
					Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "inherits", Operator: "equals", Value: json.RawMessage(`true`)}},
					RelatedParticipants: []configmodel.WorkItemRelatedParticipant{
						{RelationID: "parent", Direction: "forward"}, {RelationID: "source-way", Direction: "forward"},
					},
				}},
			},
			{ID: "source", Key: "source", Name: "来源", ReadGroupIDs: []string{group.ID}},
		},
		Fields: []configmodel.ProjectField{{ID: "inherits", Key: "inherits", Name: "继承权限", Kind: "boolean"}},
		Relations: []configmodel.Relation{
			{ID: "parent", Name: "父项", ReverseName: "子项", SourceTypeID: "note", TargetTypeID: "note"},
			{ID: "source-way", Name: "来源", ReverseName: "条目", SourceTypeID: "note", TargetTypeID: "source"},
		},
	}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "关联权限链路", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "editor")
	must(t, err)
	var path []workitemmodel.Record
	for index := range 6 {
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "note", Title: fmt.Sprintf("权限条目 %d", index), AssigneeIDs: []string{viewer.MemberID},
			Values: map[string]json.RawMessage{"inherits": json.RawMessage(fmt.Sprintf("%t", index < 5))},
		}, "")
		must(t, err)
		path = append(path, item)
	}
	for i := range len(path) - 1 {
		_, err := repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.Link{RelationID: "parent", SourceID: path[i].ID, TargetID: path[i+1].ID})
		must(t, err)
	}
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, viewer), project.ID, path[1].ID)
	must(t, err)
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, viewer), project.ID, path[0].ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	last := path[len(path)-1]
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, last.ID, workitemtx.UpdateRecordTxInput{
		Revision: last.Revision, Values: map[string]json.RawMessage{"inherits": json.RawMessage(`true`)},
	})
	must(t, err)
	_, err = repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.Link{RelationID: "parent", SourceID: last.ID, TargetID: path[3].ID})
	must(t, err)
	for _, i := range []int{3, 4, 5} {
		_, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, viewer), project.ID, path[i].ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	}
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, path[3].ID)
	must(t, err)
	terminal, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "source", Title: "受组保护的来源", AssigneeIDs: []string{viewer.MemberID},
	}, "")
	must(t, err)
	_, err = repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.Link{RelationID: "source-way", SourceID: path[3].ID, TargetID: terminal.ID})
	must(t, err)
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, viewer), project.ID, path[0].ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE records SET deleted_at=now(),deleted_by_member_id=$4
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, terminal.ID, admin.MemberID)
	must(t, err)
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, viewer), project.ID, path[0].ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = db.ExecContext(ctx, `UPDATE records SET deleted_at=NULL,deleted_by_member_id=NULL
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, terminal.ID)
	must(t, err)
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, viewer), project.ID, path[0].ID)
	must(t, err)
	assertPermissionGroupRevocationOverlap(t, db, viewer, project.ID, group.ID, http.StatusNotFound, "record_not_found", func(ctx context.Context) error {
		title := "撤权后不得提交"
		_, err := updateAPITestRecord(t, repo.WorkItems, ctx, viewer, project.ID, path[0].ID, workitemtx.UpdateRecordTxInput{Revision: path[0].Revision, Title: &title})
		return err
	})
}
