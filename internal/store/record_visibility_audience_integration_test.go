package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRelatedRecordVisibilityPathsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "末端来源可见组", MemberIDs: []string{viewer.MemberID},
	})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "关联权限链路")
	must(t, err)
	config := store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{
				ID: "note", Key: "note", Name: "条目",
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "inherits"}},
				VisibilityRules: []store.WorkItemVisibilityRule{{
					ID: "use-parent", Name: "跟随父项或来源", Match: "all",
					Conditions: []store.WorkItemVisibilityCondition{{FieldID: "inherits", Operator: "equals", Value: json.RawMessage(`true`)}},
					RelatedParticipants: []store.WorkItemRelatedParticipant{
						{RelationID: "parent", Direction: "forward"}, {RelationID: "source-way", Direction: "forward"},
					},
				}},
			},
			{ID: "source", Key: "source", Name: "来源", ReadGroupIDs: []string{group.ID}},
		},
		Fields: []store.ProjectField{{ID: "inherits", Key: "inherits", Name: "继承权限", Kind: "boolean"}},
		Relations: []store.Relation{
			{ID: "parent", Name: "父项", ReverseName: "子项", SourceTypeID: "note", TargetTypeID: "note"},
			{ID: "source-way", Name: "来源", ReverseName: "条目", SourceTypeID: "note", TargetTypeID: "source"},
		},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "关联权限链路", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "editor")
	must(t, err)
	var path []store.Record
	for index := range 6 {
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "note", Title: fmt.Sprintf("权限条目 %d", index), AssigneeIDs: []string{viewer.MemberID},
			Values: map[string]json.RawMessage{"inherits": json.RawMessage(fmt.Sprintf("%t", index < 5))},
		}, "")
		must(t, err)
		path = append(path, item)
	}
	for i := range len(path) - 1 {
		_, err := workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, store.Link{RelationID: "parent", SourceID: path[i].ID, TargetID: path[i+1].ID})
		must(t, err)
	}
	_, err = readWorkItemRecord(repo, ctx, viewer, project.ID, path[1].ID)
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, viewer, project.ID, path[0].ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	last := path[len(path)-1]
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, last.ID, store.UpdateRecordInput{
		Revision: last.Revision, Values: map[string]json.RawMessage{"inherits": json.RawMessage(`true`)},
	})
	must(t, err)
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, store.Link{RelationID: "parent", SourceID: last.ID, TargetID: path[3].ID})
	must(t, err)
	for _, i := range []int{3, 4, 5} {
		_, err := readWorkItemRecord(repo, ctx, viewer, project.ID, path[i].ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	}
	_, err = readWorkItemRecord(repo, ctx, admin, project.ID, path[3].ID)
	must(t, err)
	terminal, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "source", Title: "受组保护的来源", AssigneeIDs: []string{viewer.MemberID},
	}, "")
	must(t, err)
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, store.Link{RelationID: "source-way", SourceID: path[3].ID, TargetID: terminal.ID})
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, viewer, project.ID, path[0].ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE records SET deleted_at=now(),deleted_by_member_id=$4
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, terminal.ID, admin.MemberID)
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, viewer, project.ID, path[0].ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = db.ExecContext(ctx, `UPDATE records SET deleted_at=NULL,deleted_by_member_id=NULL
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, terminal.ID)
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, viewer, project.ID, path[0].ID)
	must(t, err)
	assertPermissionGroupRevocationOverlap(t, db, viewer, project.ID, group.ID, http.StatusNotFound, "record_not_found", func(ctx context.Context) error {
		title := "撤权后不得提交"
		_, err := updateRecordForTest(repo, ctx, viewer, project.ID, path[0].ID, store.UpdateRecordInput{Revision: path[0].Revision, Title: &title})
		return err
	})
}
