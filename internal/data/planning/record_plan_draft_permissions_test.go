package planning

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestRecordPlanDraftPermissionsActiveMembers(t *testing.T) {
	roleIDs := &configmodel.ProjectPlanDraftPermissions{EditRoleIDs: []string{"editor"}, PublishRoleIDs: []string{"publisher"}}
	flow := &workitemmodel.RecordFlowSnapshot{NodeFlow: &configmodel.ProjectNodeFlow{PlanDraftPermissions: roleIDs}}
	root := workitemmodel.Record{RoleAssignments: map[string][]string{"editor": {"editor"}, "publisher": {"publisher", "inactive"}}}
	for _, tc := range []struct {
		name, member  string
		admin         bool
		app           bool
		flow          *workitemmodel.RecordFlowSnapshot
		inactiveRoles []string
		edit, publish bool
	}{
		{name: "unconfigured baseline", member: "other", edit: true, publish: true},
		{name: "admin", member: "admin", admin: true, flow: flow, edit: true, publish: true},
		{name: "editor", member: "editor", flow: flow, edit: true},
		{name: "publisher implies edit", member: "publisher", flow: flow, edit: true, publish: true},
		{name: "inactive role", member: "inactive", flow: flow, inactiveRoles: []string{"publisher"}},
		{name: "app unconfigured", app: true, edit: true, publish: true},
		{name: "app configured", app: true, flow: flow},
		{name: "empty is admin only", member: "editor", flow: &workitemmodel.RecordFlowSnapshot{NodeFlow: &configmodel.ProjectNodeFlow{PlanDraftPermissions: &configmodel.ProjectPlanDraftPermissions{}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var subject authz.Subject
			var err error
			if tc.app {
				subject, err = authz.NewInstallationSubject("tenant", "application", "installation")
			} else {
				subject, err = authz.NewMemberSubject("tenant", tc.member)
			}
			if err != nil {
				t.Fatal(err)
			}
			record := root
			record.SetInactiveRoleIDs(tc.inactiveRoles)
			edit, publish, err := recordPlanDraftPermissions(t.Context(), planAccess{actor: planningbiz.Actor{Subject: subject}, admin: tc.admin}, record, tc.flow)
			if edit != tc.edit || publish != tc.publish || err != nil {
				t.Fatalf("edit=%v publish=%v err=%v", edit, publish, err)
			}
		})
	}
}
