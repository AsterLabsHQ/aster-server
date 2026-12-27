package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationRecordLinkDeleteSelectorOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const protectedSelector = "unlink-selector"
	const restrictedRelation, publicRelation = "unlink-restricted", "unlink-public"
	group := authzWorldResult(world.identity.CreateTenantPermissionGroup(world.ctx, identityTestSubject(t, world.admin), world.admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "解除关联分类权限", MemberIDs: []string{world.admin.MemberID, world.editor.MemberID},
	})).require(t)
	draft := world.http.definitionDraft(world.owner, world.project.ID)
	definition := draft.read().Configuration
	definition.Fields = append(definition.Fields, configmodel.ProjectField{
		ID: protectedSelector, Key: protectedSelector, Name: "受限解除关联分类", Kind: "select",
		Options: []crossspacemodel.CandidateFieldOption{{ID: "eligible", Label: "匹配"}, {ID: "other", Label: "不匹配"}},
	})
	kind := &definition.Types[0]
	kind.FieldBindings = append(kind.FieldBindings, configmodel.ProjectFieldBinding{
		FieldID: protectedSelector,
	})
	for i := range definition.Forms {
		if definition.Forms[i].ID == kind.CreateFormID {
			definition.Forms[i].Fields = append(definition.Forms[i].Fields, configmodel.ProjectFormField{FieldID: protectedSelector})
		}
	}
	definition.Relations = append(definition.Relations,
		configmodel.Relation{ID: restrictedRelation, Name: "受限解除关联", ReverseName: "反向受限解除关联",
			SourceTypeID: kind.ID, TargetTypeID: kind.ID, TargetFieldID: protectedSelector, TargetOptionID: "eligible"},
		configmodel.Relation{ID: publicRelation, Name: "公开解除关联", ReverseName: "反向公开解除关联",
			SourceTypeID: kind.ID, TargetTypeID: kind.ID, TargetFieldID: "state-world", TargetOptionID: "done-world"},
	)
	draft.publish(draft.save(definition))

	source := world.ticket("解除关联来源", "来源说明", "1", false)
	target := authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, world.project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: kind.ID, Title: "解除关联目标", Values: map[string]json.RawMessage{
			"state-world": json.RawMessage(`"done-world"`), protectedSelector: json.RawMessage(`"eligible"`),
		},
	}, "")).require(t)

	// A published relation cannot use a protected selector. Seed restricted
	// metadata locally to verify the delete guard also handles persisted rows.
	selectorUpdate := authzWorldResult(world.db.ExecContext(world.ctx, `UPDATE field_defs SET read_group_ids=ARRAY[$5::text]
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,$3,$4)`,
		world.admin.TenantID, world.project.ID, kind.ID, protectedSelector, group.ID)).require(t)
	if changed := authzWorldResult(selectorUpdate.RowsAffected()).require(t); changed != 1 {
		t.Fatalf("updated %d relation selectors, want 1", changed)
	}

	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsWrite}
	subject := openPlatformTestSubject(t, world.admin)
	app := authzWorldResult(world.platform.CreateApplication(world.ctx, subject, "link-delete-selector-test", openplatformbiz.CreateApplicationInput{
		Name: "仅写关联应用", Visibility: "private", Scopes: scopes,
	})).require(t)
	installation := authzWorldResult(world.platform.InstallApplication(world.ctx, subject, "link-delete-selector-test", openplatformbiz.InstallApplicationInput{
		ApplicationID: app.ID, Scopes: scopes,
	})).require(t)
	authzWorldResult(world.platform.PutApplicationProjectGrant(world.ctx, subject, "link-delete-selector-test", installation.Installation.ID, world.project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})).require(t)
	token := authzWorldResult(world.platform.IssueApplicationToken(world.ctx, installation.Installation.TenantID, installation.ClientID, installation.ClientSecret, scopes)).require(t)
	appWriter := "Bearer " + token.AccessToken

	project := "/open/v1/projects/" + world.project.ID
	restricted := workitemmodel.Link{RelationID: restrictedRelation, SourceID: source.ID, TargetID: target.ID}
	public := workitemmodel.Link{RelationID: publicRelation, SourceID: source.ID, TargetID: target.ID}
	remove := func(credential string, link workitemmodel.Link) testworld.Query {
		return world.query(http.MethodDelete, credential, "", func(string) (string, any) {
			return project + "/links/" + link.RelationID + "/" + link.SourceID + "/" + link.TargetID, nil
		})
	}
	contains := func(credential, relationID string) bool {
		t.Helper()
		page := authzImportDecode[recordLinkHTTPPage](t,
			world.get(credential, project+"/records/"+source.ID+"/links"), http.StatusOK)
		return slices.ContainsFunc(page.Items, func(item recordLinkHTTPItem) bool { return item.RelationID == relationID })
	}

	captureAuthzWorld(t, "authorized remove of an absent restricted edge", remove(world.reader, restricted), http.StatusNoContent, 1)
	group = authzWorldResult(world.identity.UpdateTenantPermissionGroup(world.ctx, identityTestSubject(t, world.admin), world.admin.RequestID, group.ID,
		identitybiz.UpdateTenantPermissionGroupInput{Name: group.Name, Revision: group.Revision, Active: true,
			MemberIDs: []string{world.admin.MemberID}})).require(t)
	memberDenied := authzImportProblem(t, remove(world.reader, restricted), http.StatusForbidden, "record_field_read_forbidden")
	appDenied := authzImportProblem(t, remove(appWriter, restricted), http.StatusForbidden, "record_field_read_forbidden")
	if err := testworld.Equal(memberDenied, appDenied); err != nil {
		t.Fatalf("active absent edge denial differs by subject type: %v", err)
	}

	authzWorldResult(world.workItems.CreateLink(world.ctx, workItemActorForAPITest(t, world.admin), world.project.ID, restricted)).require(t)
	for _, credential := range []string{world.reader, appWriter} {
		current := authzImportProblem(t, remove(credential, restricted), http.StatusForbidden, "record_field_read_forbidden")
		if err := testworld.Equal(memberDenied, current); err != nil {
			t.Fatalf("protected edge occupancy changed the denial: %v", err)
		}
	}
	if !contains(world.owner, restrictedRelation) || contains(world.reader, restrictedRelation) {
		t.Fatal("the failed command must retain the edge, visible only to the authorized reader")
	}

	authzWorldResult(world.identity.UpdateTenantPermissionGroup(world.ctx, identityTestSubject(t, world.admin), world.admin.RequestID, group.ID,
		identitybiz.UpdateTenantPermissionGroupInput{Name: group.Name, Revision: group.Revision, Active: true,
			MemberIDs: []string{world.admin.MemberID, world.editor.MemberID}})).require(t)
	adminActor := workItemActorForAPITest(t, world.admin)
	current := authzWorldResult(world.workItems.Record(world.ctx, adminActor, world.project.ID, target.ID)).require(t)
	archived := authzWorldResult(world.workItems.SetRecordArchived(world.ctx, adminActor, world.project.ID, target.ID, current.WorkItemRevision, true)).require(t)
	authzImportProblem(t, remove(world.reader, restricted), http.StatusConflict, "record_link_archived")
	authzImportProblem(t, remove(appWriter, restricted), http.StatusNotFound, "record_not_found")
	authzWorldResult(world.workItems.SetRecordArchived(world.ctx, adminActor, world.project.ID, target.ID, archived.WorkItemRevision, false)).require(t)

	// Exercise deletion of a retained edge whose selector no longer matches.
	// The normal field write rejects this state, so keep it local to this fixture.
	changed := authzWorldResult(world.db.ExecContext(world.ctx, `UPDATE records
		SET attributes = jsonb_set(attributes, ARRAY[$4::text], to_jsonb('other'::text))
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, world.admin.TenantID, world.project.ID, target.ID, protectedSelector)).require(t)
	if rows := authzWorldResult(changed.RowsAffected()).require(t); rows != 1 {
		t.Fatalf("updated %d targets instead of one", rows)
	}
	for range 2 {
		captureAuthzWorld(t, "remove with the selector readable and the option mismatched", remove(world.reader, restricted), http.StatusNoContent, 1)
	}
	if contains(world.owner, restrictedRelation) {
		t.Fatal("the authorized member did not remove the retained edge")
	}

	authzWorldResult(world.workItems.CreateLink(world.ctx, workItemActorForAPITest(t, world.admin), world.project.ID, public)).require(t)
	for range 2 {
		captureAuthzWorld(t, "write-only installation with a public selector", remove(appWriter, public), http.StatusNoContent, 1)
	}
	if contains(world.owner, publicRelation) {
		t.Fatal("the authorized installation did not remove the public edge")
	}
}
