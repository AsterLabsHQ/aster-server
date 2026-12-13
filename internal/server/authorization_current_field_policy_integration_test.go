package server_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCurrentRecordFieldPolicySQLGoParityOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	otherEditor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	createGroup := func(name string, members ...string) identitymodel.TenantPermissionGroup {
		t.Helper()
		group, err := world.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitymodel.CreateTenantPermissionGroupInput{
			Name: name, MemberIDs: members,
		})
		must(t, err)
		return group
	}
	readers := createGroup("字段可读组", editor.MemberID, viewer.MemberID)
	private := createGroup("字段私有组", admin.MemberID)
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "当前工作项字段权限")
	must(t, err)

	const publicField, roleField, groupField, privateField = "priority", "evidence", "group-review", "private-review"
	definition := projectfixture.SampleDefinition()
	definition.Types[0].FieldBindings[1] = configmodel.ProjectFieldBinding{FieldID: roleField, ReadRoleIDs: []string{"qa"}}
	definition.Fields = append(definition.Fields,
		configmodel.ProjectField{ID: groupField, Key: groupField, Name: "组内评审", Kind: "text"},
		configmodel.ProjectField{ID: privateField, Key: privateField, Name: "私有评审", Kind: "text"},
	)
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: groupField, ReadGroupIDs: []string{readers.ID}},
		configmodel.ProjectFieldBinding{FieldID: privateField, ReadGroupIDs: []string{private.ID}},
	)
	release := publishAPITestTemplate(t, world, admin, space.ID, definition)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{
		Name: "列表与详情字段权限一致性", SpaceID: space.ID,
	}, release)
	must(t, err)
	for _, membership := range []struct {
		actor testworld.Actor
		role  string
	}{{editor, "editor"}, {otherEditor, "editor"}, {viewer, "viewer"}} {
		_, err := world.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, membership.actor.MemberID, "member")
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, membership.actor.MemberID, membership.role)
		must(t, err)
	}

	fieldIDs := []string{publicField, roleField, groupField, privateField}
	stored := map[string]json.RawMessage{
		publicField:  json.RawMessage(`"urgent"`),
		roleField:    json.RawMessage(`"role-specific review"`),
		groupField:   json.RawMessage(`"group-only review"`),
		privateField: json.RawMessage(`"private review"`),
	}
	createRecord := func(title string, roles map[string][]string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "bug", Title: title, Values: maps.Clone(stored), RoleAssignments: roles,
		}, "")
		must(t, err)
		return item
	}
	withRole := createRecord("当前工作项已分配权限角色", map[string][]string{"qa": {editor.MemberID}})
	otherRole := createRecord("其他工作项的角色不能授权本条", map[string][]string{
		"qa": {otherEditor.MemberID}, "developer": {editor.MemberID},
	})

	cases := []struct {
		name          string
		actor         testworld.Actor
		visibleFields map[string][]string
	}{
		{"role holder and group member", editor, map[string][]string{
			withRole.ID:  {publicField, roleField, groupField},
			otherRole.ID: {publicField, groupField},
		}},
		{"other role holder without group", otherEditor, map[string][]string{
			withRole.ID:  {publicField},
			otherRole.ID: {publicField, roleField},
		}},
		{"viewer with group membership", viewer, map[string][]string{
			withRole.ID:  {publicField, groupField},
			otherRole.ID: {publicField, groupField},
		}},
		{"direct administrator", admin, map[string][]string{
			withRole.ID:  fieldIDs,
			otherRole.ID: fieldIDs,
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			page, err := world.WorkItemQuery.QueryRecords(ctx, workitemquery.MemberCaller(identityTestSubject(t, test.actor)), project.ID, workitemquery.RecordQueryInput{
				TypeIDs: []string{"bug"}, FieldIDs: &fieldIDs,
			})
			must(t, err)
			if len(page.Items) != len(test.visibleFields) || page.NextCursor != "" {
				t.Fatalf("expected the same two visible records: %+v", page)
			}
			seen := make(map[string]bool, len(page.Items))
			for _, item := range page.Items {
				keys, known := test.visibleFields[item.ID]
				if !known || seen[item.ID] {
					t.Fatalf("unexpected or repeated record %s", item.ID)
				}
				seen[item.ID] = true
				expected := make(map[string]json.RawMessage, len(keys))
				for _, fieldID := range keys {
					expected[fieldID] = stored[fieldID]
				}
				detail, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, test.actor), project.ID, item.ID)
				must(t, err)
				if !reflect.DeepEqual(item.Values, expected) || !reflect.DeepEqual(detail.Values, expected) {
					t.Fatalf("record %s SQL fields %+v, Go fields %+v, expected %+v",
						item.ID, item.Values, detail.Values, expected)
				}
			}
		})
	}

	// The role field has no write selector. Only the record-specific read
	// decision can block the editor's exact patch.
	change := map[string]json.RawMessage{roleField: json.RawMessage(`"edited review"`)}
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, otherRole.ID, workitemtx.UpdateRecordTxInput{
		Revision: otherRole.Revision, Values: change,
	})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	unchanged, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, otherRole.ID)
	must(t, err)
	if unchanged.Revision != otherRole.Revision || !reflect.DeepEqual(unchanged.Values, stored) {
		t.Fatalf("read-denied patch changed the stored record: %+v", unchanged)
	}
	updated, err := updateAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, withRole.ID, workitemtx.UpdateRecordTxInput{
		Revision: withRole.Revision, Values: change,
	})
	must(t, err)
	if updated.Revision != withRole.Revision+1 || string(updated.Values[roleField]) != string(change[roleField]) {
		t.Fatalf("same actor could not write its readable field: %+v", updated)
	}
}
